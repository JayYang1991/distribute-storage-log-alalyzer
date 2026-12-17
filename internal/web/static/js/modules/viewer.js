// 分布式系统日志分析系统 - 在线日志查看器与文件树模块 (DOM滑动窗口流式渲染与多标签)

(function() {
  const app = window.app || {};
  Object.assign(app, {
  // ================= 在线文件树与日志查看 =================

  async viewFiles(archiveID, targetFilePath = "", targetLine = 0, keyword = "", targetSubMatch = "") {
    this.currentViewingArchiveID = archiveID;
    this.currentViewingFile = null;
    this.browserFiles = [];
    this.viewerMatches = [];
    this.viewerMatchIndex = -1;
    this.expandedDirs = new Set();
    this._filterCollapsedDirs = new Set();
    this.fileTreeRoot = null;
    this._fileTreeSourceFiles = null;
    this._fileTreeVirtualState = null;
    this._treeMatchStamp = 0;
    this._fileTreeComposition = false;
    if (this._fileTreeFilterTimer) {
      clearTimeout(this._fileTreeFilterTimer);
      this._fileTreeFilterTimer = null;
    }
    this.currentTreeFilter = "";
    if (typeof this.resetArchiveSearchState === "function") {
      this.resetArchiveSearchState(archiveID);
    }

    const titleEl = document.getElementById("file-browser-title");
    if (titleEl) {
      const arc = (this.archives || []).find(a => a.id === archiveID) ||
        (this.shareInfo && this.shareInfo.archive && this.shareInfo.archive.id === archiveID ? this.shareInfo.archive : null);
      if (arc) {
        const catName = arc.category || "Generic";
        titleEl.innerHTML = `📁 ${this.escape(arc.filename)} <span class="badge badge-primary" style="font-size: 11px; margin-left: 8px; font-weight: 500;">🏷️ ${this.escape(catName)}</span>`;
      } else {
        titleEl.innerText = "📁 日志文件解包浏览与分析";
      }
    }

    document.getElementById("viewer-filepath").innerText = "请从左侧选择文件...";
    document.getElementById("viewer-content").innerHTML = "";
    document.getElementById("viewer-meta").innerText = "";
    const dlBtn = document.getElementById("btn-download-current-file");
    if (dlBtn) dlBtn.style.display = "none";
    const shareFileBtn = document.getElementById("btn-share-current-file");
    if (shareFileBtn) shareFileBtn.style.display = "none";
    const singleFileAiBtn = document.getElementById("btn-single-file-ai");
    if (singleFileAiBtn) singleFileAiBtn.style.display = "none";
    const statusBadge = document.getElementById("viewer-scroll-status");
    if (statusBadge) statusBadge.style.display = "none";

    const btnToggleCsv = document.getElementById("btn-toggle-csv-view");
    if (btnToggleCsv) btnToggleCsv.style.display = "none";
    const csvWrapper = document.getElementById("csv-viewer-wrapper");
    if (csvWrapper) csvWrapper.style.display = "none";
    const panesContainer = document.getElementById("viewer-panes-container");
    if (panesContainer) panesContainer.style.display = "flex";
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
    this.isArchiveSearchTabActive = (!targetFilePath || targetFilePath === "__search__");
    this.renderViewerTabs();

    this.viewerStream = {
      loadedLines: [],
      baseStartLine: 1,
      renderedStartIdx: 0,
      topSpacerHeight: 0,
      isLoadingMore: false,
      isLoadingPrev: false,
      hasMore: false,
      totalLines: 0,
      batchSize: 500,
      maxDomLines: 3000,
      pruneThreshold: 500,
    };
    this.currentFileLines = [];

    const filterInput = document.getElementById("browser-tree-filter");
    if (filterInput) filterInput.value = "";
    const filterClearBtn = document.getElementById("browser-tree-filter-clear");
    if (filterClearBtn) filterClearBtn.style.display = "none";
    const filterStatusEl = document.getElementById("browser-tree-filter-status");
    if (filterStatusEl) {
      filterStatusEl.style.display = "none";
      filterStatusEl.innerText = "";
    }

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

      // 若指定了具体目标文件，则打开该目标文件；否则默认不打开任何文件，仅展示全局检索界面
      let fileToOpen = null;
      if (targetFilePath && targetFilePath !== "__search__") {
        fileToOpen = this.browserFiles.find(f => !f.is_directory && f.relative_path === targetFilePath);
        if (!fileToOpen) {
          fileToOpen = this.browserFiles.find(f => !f.is_directory && (f.relative_path.endsWith(targetFilePath) || targetFilePath.endsWith(f.relative_path)));
        }
      }

      if (fileToOpen) {
        this.ensureParentDirsExpanded(fileToOpen.relative_path);
      }

      this.renderFileTree(archiveID, this.browserFiles);

      if (!fileToOpen) {
        this.switchToArchiveSearchTab();
        if (keyword) {
          const kwEl = document.getElementById("search-keyword");
          if (kwEl) kwEl.value = keyword;
          this.doSearch(1);
        }
      } else {
        this.isArchiveSearchTabActive = false;
        this.loadFileContent(archiveID, fileToOpen.relative_path, fileToOpen.size, targetLine, keyword, 1, 500, targetSubMatch);
      }

      // 根据是否从诊断报告界面或单文件推演唤起，动态控制“◀ 返回诊断报告”或“◀ 返回单文件 AI 推演”按钮展示
      const retDiagBtn = document.getElementById("btn-return-diagnosis");
      const diagModal = document.getElementById("modal-diagnosis");
      const retSingleAiBtn = document.getElementById("btn-return-single-ai");
      const singleAiModal = document.getElementById("modal-single-file-ai");

      const isFromSingleAi = !!this.fromSingleFileAI || (singleAiModal && singleAiModal.classList.contains("active"));
      if (retSingleAiBtn) {
        retSingleAiBtn.style.display = isFromSingleAi ? "inline-flex" : "none";
      }
      if (retDiagBtn) {
        retDiagBtn.style.display = (!isFromSingleAi && diagModal && diagModal.classList.contains("active")) ? "inline-flex" : "none";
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
    if (tab === "search") {
      this.switchToArchiveSearchTab();
    }
  },

  getFileTreeCollator() {
    if (!this._fileTreeCollator && typeof Intl !== "undefined" && typeof Intl.Collator === "function") {
      this._fileTreeCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });
    }
    return this._fileTreeCollator || null;
  },

  getCompiledChartScriptMatchers() {
    const scripts = Array.isArray(this.chartScripts) ? this.chartScripts : [];
    let fp = `${scripts.length}:`;
    for (let i = 0; i < scripts.length; i++) {
      const s = scripts[i];
      if (s && s.enabled && s.file_pattern) {
        fp += `${s.id || i}=${s.file_pattern};`;
      }
    }
    if (this._compiledChartMatchers && this._compiledChartMatchersFingerprint === fp) {
      return {
        matchers: this._compiledChartMatchers,
        version: this._compiledChartMatchersVersion || 0,
      };
    }
    const matchers = [];
    for (let i = 0; i < scripts.length; i++) {
      const s = scripts[i];
      if (!s || !s.enabled || !s.file_pattern) continue;
      try {
        const re = new RegExp(s.file_pattern);
        const isFlame = Boolean(
          s.interpreter === "native:perf" ||
          (s.id && s.id.includes("perf")) ||
          (s.name && (s.name.includes("perf") || s.name.includes("火焰图")))
        );
        matchers.push({ re, isFlame });
      } catch (_) {
        // 忽略非法正则规则
      }
    }
    this._compiledChartMatchers = matchers;
    this._compiledChartMatchersFingerprint = fp;
    this._compiledChartMatchersVersion = (this._compiledChartMatchersVersion || 0) + 1;
    return {
      matchers,
      version: this._compiledChartMatchersVersion,
    };
  },

  getFileTreeIcon(node) {
    if (!node || node.isDirectory) return "📁";
    const { matchers, version } = this.getCompiledChartScriptMatchers();
    if (node._cachedIcon && node._cachedIconVersion === version) {
      return node._cachedIcon;
    }
    let icon = "📄";
    for (let i = 0; i < matchers.length; i++) {
      const m = matchers[i];
      if (m.re.test(node.path) || m.re.test(node.name)) {
        icon = m.isFlame ? "🔥" : "📈";
        node._cachedIcon = icon;
        node._cachedIconVersion = version;
        return icon;
      }
    }
    const ext = node.ext || "";
    if (ext === "conf" || ext === "cfg" || ext === "ini" || ext === "yaml" || ext === "yml" || ext === "json" || ext === "toml" || ext === "xml") {
      icon = "⚙️";
    } else if (ext === "csv") {
      icon = "📊";
    } else if (ext === "log" || ext === "txt" || ext === "out" || ext === "err") {
      icon = "📝";
    } else if (ext === "tar" || ext === "gz" || ext === "zip" || ext === "bz2" || ext === "xz") {
      icon = "📦";
    }
    node._cachedIcon = icon;
    node._cachedIconVersion = version;
    return icon;
  },

  // 构建目录层级树结构（预计算小写索引、排序子列表与扁平叶节点数组，避免 2w+ 文件搜索重复排序与拷贝）
  buildFileTree(files) {
    const root = {
      name: "",
      nameLower: "",
      path: "",
      pathLower: "",
      isDirectory: true,
      parent: null,
      children: {},
      sortedChildren: [],
      file: null,
      totalFiles: 0,
      _matchStamp: 0,
      _childMatchStamp: 0,
      _matchedFiles: 0,
      _leafNodes: [],
      _dirNodes: [],
    };

    const leafNodes = [];
    const dirNodes = [];
    const list = files || [];

    for (let fi = 0; fi < list.length; fi++) {
      const f = list[fi];
      if (!f || this.isInternalIndexFile(f.relative_path)) continue;
      const cleanPath = (f.relative_path || "").replace(/^(?:\.[\/\\]+|[\/\\]+)+/, "");
      if (!cleanPath) continue;

      const parts = cleanPath.split("/").filter(Boolean);
      let curr = root;
      let accPath = "";

      for (let idx = 0; idx < parts.length; idx++) {
        const part = parts[idx];
        accPath = accPath ? `${accPath}/${part}` : part;
        const isLast = idx === parts.length - 1;
        const isDir = isLast ? !!f.is_directory : true;

        let child = curr.children[part];
        if (!child) {
          const dotIdx = part.lastIndexOf(".");
          const ext = (!isDir && dotIdx > 0 && dotIdx + 1 < part.length) ? part.slice(dotIdx + 1).toLowerCase() : "";
          const fObj = isLast && !f.is_directory ? f : null;
          const sizeStr = fObj && fObj.size > 0
            ? (fObj.size > 1024 * 1024 ? `${(fObj.size / (1024 * 1024)).toFixed(1)} MB` : `${(fObj.size / 1024).toFixed(1)} KB`)
            : "";
          child = {
            name: part,
            nameLower: part.toLowerCase(),
            path: accPath,
            pathLower: accPath.toLowerCase(),
            isDirectory: isDir,
            parent: curr,
            children: {},
            sortedChildren: [],
            file: fObj,
            ext: ext,
            sizeStr: sizeStr,
            totalFiles: 0,
            _matchStamp: 0,
            _childMatchStamp: 0,
            _matchedFiles: 0,
            _cachedIcon: "",
            _cachedIconVersion: -1,
          };
          curr.children[part] = child;
          if (isDir) {
            dirNodes.push(child);
          } else {
            leafNodes.push(child);
          }
        } else if (isLast && !f.is_directory) {
          child.file = f;
          if (child.isDirectory) {
            child.isDirectory = false;
            const dotIdx = part.lastIndexOf(".");
            child.ext = (dotIdx > 0 && dotIdx + 1 < part.length) ? part.slice(dotIdx + 1).toLowerCase() : "";
            leafNodes.push(child);
          }
          child.sizeStr = f.size > 0
            ? (f.size > 1024 * 1024 ? `${(f.size / (1024 * 1024)).toFixed(1)} MB` : `${(f.size / 1024).toFixed(1)} KB`)
            : "";
        }
        curr = child;
      }
    }

    const collator = this.getFileTreeCollator();
    const sortNodes = (a, b) => {
      if (a.isDirectory !== b.isDirectory) {
        return a.isDirectory ? -1 : 1;
      }
      if (collator) return collator.compare(a.name, b.name);
      return a.name.localeCompare(b.name);
    };

    function calcAndSort(node) {
      if (!node.isDirectory) return 1;
      const childrenArr = Object.values(node.children);
      let sum = 0;
      for (let i = 0; i < childrenArr.length; i++) {
        sum += calcAndSort(childrenArr[i]);
      }
      childrenArr.sort(sortNodes);
      node.sortedChildren = childrenArr;
      node.totalFiles = sum;
      return sum;
    }
    calcAndSort(root);

    root._leafNodes = leafNodes.filter(n => !n.isDirectory);
    root._dirNodes = dirNodes;
    this._fileTreeSourceFiles = files;
    this._treeMatchStamp = 0;
    this._filterCollapsedDirs = new Set();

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
      if (this._filterCollapsedDirs) {
        this._filterCollapsedDirs.delete(acc);
      }
    }
  },

  // 全部展开目录树
  expandAllTreeDirs(doRender = true) {
    if (this.currentTreeFilter) {
      if (this._filterCollapsedDirs) this._filterCollapsedDirs.clear();
      if (doRender) {
        this.renderFileTree(this.currentViewingArchiveID, this.browserFiles, this.currentTreeFilter);
      }
      return;
    }
    if (!this.expandedDirs) this.expandedDirs = new Set();
    if (!this.fileTreeRoot) return;
    const dirs = this.fileTreeRoot._dirNodes || [];
    if (dirs.length > 0) {
      for (let i = 0; i < dirs.length; i++) {
        if (dirs[i].path) this.expandedDirs.add(dirs[i].path);
      }
    } else {
      const addDirs = (node) => {
        if (node.isDirectory && node.path) {
          this.expandedDirs.add(node.path);
        }
        Object.values(node.children || {}).forEach(addDirs);
      };
      addDirs(this.fileTreeRoot);
    }
    if (doRender) {
      this.renderFileTree(this.currentViewingArchiveID, this.browserFiles, this.currentTreeFilter);
    }
  },

  // 全部折叠目录树
  collapseAllTreeDirs() {
    if (this.currentTreeFilter) {
      if (!this._filterCollapsedDirs) this._filterCollapsedDirs = new Set();
      const dirs = this.fileTreeRoot?._dirNodes || [];
      for (let i = 0; i < dirs.length; i++) {
        if (dirs[i].path) this._filterCollapsedDirs.add(dirs[i].path);
      }
      if (this.currentViewingFile && this.currentViewingFile.relPath) {
        this.ensureParentDirsExpanded(this.currentViewingFile.relPath);
      }
      this.renderFileTree(this.currentViewingArchiveID, this.browserFiles, this.currentTreeFilter);
      return;
    }
    if (!this.expandedDirs) this.expandedDirs = new Set();
    this.expandedDirs.clear();
    if (this.currentViewingFile && this.currentViewingFile.relPath) {
      this.ensureParentDirsExpanded(this.currentViewingFile.relPath);
    }
    this.renderFileTree(this.currentViewingArchiveID, this.browserFiles, this.currentTreeFilter);
  },

  // 点击切换单个目录展开/折叠（搜索过滤态折叠状态与常规浏览完全隔离）
  toggleDir(archiveID, dirPath) {
    if (this.currentTreeFilter) {
      if (!this._filterCollapsedDirs) this._filterCollapsedDirs = new Set();
      if (this._filterCollapsedDirs.has(dirPath)) {
        this._filterCollapsedDirs.delete(dirPath);
      } else {
        this._filterCollapsedDirs.add(dirPath);
      }
      this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
      return;
    }
    if (!this.expandedDirs) this.expandedDirs = new Set();
    if (this.expandedDirs.has(dirPath)) {
      this.expandedDirs.delete(dirPath);
    } else {
      this.expandedDirs.add(dirPath);
    }
    this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
  },

  onFileTreeCompositionStart() {
    this._fileTreeComposition = true;
  },

  onFileTreeCompositionEnd(query) {
    this._fileTreeComposition = false;
    this.filterFileTree(query);
  },

  // 过滤目录树（防抖 + IME 保护，避免 2w+ 文件每次按键阻塞主线程）
  filterFileTree(query) {
    const raw = query || "";
    const clearBtn = document.getElementById("browser-tree-filter-clear");
    if (clearBtn) clearBtn.style.display = raw.trim() ? "inline-flex" : "none";
    if (this._fileTreeComposition) return;

    if (this._fileTreeFilterTimer) {
      clearTimeout(this._fileTreeFilterTimer);
      this._fileTreeFilterTimer = null;
    }

    const totalCount = Array.isArray(this.browserFiles) ? this.browserFiles.length : 0;
    if (totalCount > 500) {
      this._fileTreeFilterTimer = setTimeout(() => {
        this._fileTreeFilterTimer = null;
        this.filterFileTreeNow(raw);
      }, 120);
    } else {
      this.filterFileTreeNow(raw);
    }
  },

  filterFileTreeNow(query) {
    if (this._fileTreeFilterTimer) {
      clearTimeout(this._fileTreeFilterTimer);
      this._fileTreeFilterTimer = null;
    }
    this.currentTreeFilter = (query || "").trim();
    if (this._filterCollapsedDirs) {
      this._filterCollapsedDirs.clear();
    } else {
      this._filterCollapsedDirs = new Set();
    }
    const clearBtn = document.getElementById("browser-tree-filter-clear");
    if (clearBtn) clearBtn.style.display = this.currentTreeFilter ? "inline-flex" : "none";
    const container = document.getElementById("file-tree-container");
    if (container) container.scrollTop = 0;
    this.renderFileTree(this.currentViewingArchiveID, this.browserFiles, this.currentTreeFilter);
  },

  clearFileTreeFilter() {
    const inp = document.getElementById("browser-tree-filter");
    if (inp) inp.value = "";
    this.filterFileTreeNow("");
  },

  // 针对搜索关键字剪枝树结构（保留兼容 API，不再污染 this.expandedDirs）
  pruneTree(node, query) {
    const q = (query || "").toLowerCase();
    const nameLower = node.nameLower || (node.name || "").toLowerCase();
    const pathLower = node.pathLower || (node.path || "").toLowerCase();
    const nameMatches = nameLower.includes(q) || pathLower.includes(q);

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
      return {
        ...node,
        children: prunedChildren
      };
    }
    return null;
  },

  buildFileTreeHighlightRegex(query) {
    const q = (query || "").trim();
    if (!q) return null;
    const tokens = q.split(/\s+/).filter(Boolean);
    if (tokens.length === 0) return null;
    const unique = Array.from(new Set(tokens)).sort((a, b) => b.length - a.length);
    try {
      return new RegExp(unique.map(t => this.escapeRegex(t)).join("|"), "gi");
    } catch (_) {
      return null;
    }
  },

  // 关键字高亮渲染辅助函数 (先精确按正则分段，再独立转义，杜绝破坏 HTML 实体与 XSS 注入)
  highlightMatch(rawText, query, precompiledRegex = null) {
    if (!rawText) return "";
    if (!precompiledRegex && (!query || !query.trim())) return this.escape(rawText);
    const reg = precompiledRegex || this.buildFileTreeHighlightRegex(query);
    if (!reg) return this.escape(rawText);
    reg.lastIndex = 0;
    let result = "";
    let lastIndex = 0;
    let match;
    while ((match = reg.exec(rawText)) !== null) {
      if (match[0].length === 0) {
        reg.lastIndex++;
        continue;
      }
      result += this.escape(rawText.substring(lastIndex, match.index));
      result += `<mark class="v-match">${this.escape(match[0])}</mark>`;
      lastIndex = reg.lastIndex;
    }
    result += this.escape(rawText.substring(lastIndex));
    return result;
  },

  // O(N) 零克隆过滤 + 扁平化可见行（支持空格多关键字 AND 匹配）
  computeVisibleTreeRows(root, filterQuery) {
    const rows = [];
    if (!root) return { rows, matchedFileCount: 0, totalFileCount: 0 };

    const q = (filterQuery || "").trim().toLowerCase();
    const totalFileCount = root.totalFiles || 0;

    if (!q) {
      const expanded = this.expandedDirs || new Set();
      const collectNormal = (dirNode, depth) => {
        const list = dirNode.sortedChildren || [];
        for (let i = 0; i < list.length; i++) {
          const child = list[i];
          if (child.isDirectory) {
            const isExp = expanded.has(child.path);
            rows.push({ node: child, depth, isExpanded: isExp, badgeCount: child.totalFiles });
            if (isExp) {
              collectNormal(child, depth + 1);
            }
          } else {
            rows.push({ node: child, depth, isExpanded: false, badgeCount: 0 });
          }
        }
      };
      collectNormal(root, 0);
      return { rows, matchedFileCount: totalFileCount, totalFileCount };
    }

    const tokens = q.split(/\s+/).filter(Boolean);
    const singleToken = tokens.length === 1 ? tokens[0] : "";
    const matchNode = (node) => {
      const p = node.pathLower || "";
      if (singleToken) return p.indexOf(singleToken) !== -1;
      for (let i = 0; i < tokens.length; i++) {
        if (p.indexOf(tokens[i]) === -1) return false;
      }
      return true;
    };

    const stamp = (this._treeMatchStamp = (this._treeMatchStamp || 0) + 1);
    let matchedFileCount = 0;

    const leaves = root._leafNodes || [];
    for (let i = 0; i < leaves.length; i++) {
      const leaf = leaves[i];
      if (!matchNode(leaf)) continue;
      leaf._matchStamp = stamp;
      matchedFileCount++;
      let p = leaf.parent;
      while (p) {
        if (p._childMatchStamp !== stamp) {
          p._childMatchStamp = stamp;
          p._matchedFiles = 0;
        }
        p._matchedFiles++;
        p = p.parent;
      }
    }

    const dirs = root._dirNodes || [];
    for (let i = 0; i < dirs.length; i++) {
      const dir = dirs[i];
      if (dir._matchStamp === stamp || dir._childMatchStamp === stamp) continue;
      if (matchNode(dir)) {
        dir._matchStamp = stamp;
        let p = dir.parent;
        while (p) {
          if (p._childMatchStamp === stamp) break;
          p._childMatchStamp = stamp;
          p._matchedFiles = 0;
          p = p.parent;
        }
      }
    }

    if (root._childMatchStamp !== stamp && root._matchStamp !== stamp) {
      return { rows, matchedFileCount: 0, totalFileCount };
    }

    const filterCollapsed = this._filterCollapsedDirs || new Set();
    const collectFiltered = (dirNode, depth) => {
      const list = dirNode.sortedChildren || [];
      for (let i = 0; i < list.length; i++) {
        const child = list[i];
        if (child.isDirectory) {
          const hasChildMatch = child._childMatchStamp === stamp;
          const selfMatch = child._matchStamp === stamp;
          if (!hasChildMatch && !selfMatch) continue;
          const isExp = hasChildMatch && !filterCollapsed.has(child.path);
          const badge = hasChildMatch ? child._matchedFiles : 0;
          rows.push({ node: child, depth, isExpanded: isExp, badgeCount: badge });
          if (isExp) {
            collectFiltered(child, depth + 1);
          }
        } else if (child._matchStamp === stamp) {
          rows.push({ node: child, depth, isExpanded: false, badgeCount: 0 });
        }
      }
    };
    collectFiltered(root, 0);

    return { rows, matchedFileCount, totalFileCount };
  },

  bindFileTreeEvents(container) {
    if (!container || container._virtualTreeBound) return;
    container._virtualTreeBound = true;

    container.addEventListener("scroll", () => {
      if (this._fileTreeScrollRaf) return;
      if (typeof requestAnimationFrame === "function") {
        this._fileTreeScrollRaf = requestAnimationFrame(() => {
          this._fileTreeScrollRaf = 0;
          this.renderFileTreeVirtualWindow(false);
        });
      } else {
        this.renderFileTreeVirtualWindow(false);
      }
    });

    container.addEventListener("click", (e) => {
      const state = this._fileTreeVirtualState;
      if (!state || !state.rows) return;

      const dlBtn = e.target && e.target.closest ? e.target.closest(".btn-tree-download") : null;
      if (dlBtn) {
        e.stopPropagation();
        const rowEl = dlBtn.closest(".file-tree-item");
        const rowIdx = rowEl ? parseInt(rowEl.getAttribute("data-row-idx") || "-1", 10) : -1;
        const row = rowIdx >= 0 ? state.rows[rowIdx] : null;
        if (row && row.node) {
          const targetPath = (row.node.file && row.node.file.relative_path) ? row.node.file.relative_path : row.node.path;
          this.downloadFile(state.archiveID, targetPath);
        }
        return;
      }

      const itemEl = e.target && e.target.closest ? e.target.closest(".file-tree-item") : null;
      if (!itemEl) return;
      const rowIdx = parseInt(itemEl.getAttribute("data-row-idx") || "-1", 10);
      const row = rowIdx >= 0 ? state.rows[rowIdx] : null;
      if (!row || !row.node) return;

      if (row.node.isDirectory) {
        e.stopPropagation();
        this.toggleDir(state.archiveID, row.node.path);
        return;
      }

      const viewport = container.querySelector(".file-tree-virtual-viewport");
      if (viewport) {
        viewport.querySelectorAll(".file-tree-file.active").forEach(el => el.classList.remove("active"));
      }
      itemEl.classList.add("active");
      const f = row.node.file;
      const targetPath = (f && f.relative_path) ? f.relative_path : row.node.path;
      this.loadFileContent(state.archiveID, targetPath, f ? f.size : 0);
    });
  },

  renderFileTreeVirtualWindow(force = false) {
    const state = this._fileTreeVirtualState;
    const container = document.getElementById("file-tree-container");
    if (!state || !container) return;

    const rows = state.rows || [];
    const ROW_HEIGHT = 28;
    const OVERSCAN = 12;
    const viewH = container.clientHeight > 0 ? container.clientHeight : 600;
    const scrollTop = Math.max(0, container.scrollTop || 0);
    const startIdx = Math.max(0, Math.floor(scrollTop / ROW_HEIGHT) - OVERSCAN);
    const visibleCount = Math.ceil(viewH / ROW_HEIGHT) + OVERSCAN * 2;
    const endIdx = Math.min(rows.length, startIdx + visibleCount);

    if (!force && startIdx === state.lastStart && endIdx === state.lastEnd) {
      return;
    }
    state.lastStart = startIdx;
    state.lastEnd = endIdx;

    const viewport = container.querySelector(".file-tree-virtual-viewport");
    if (!viewport) return;

    viewport.style.transform = `translateY(${startIdx * ROW_HEIGHT}px)`;

    const activeRelPath = this.currentViewingFile ? this.currentViewingFile.relPath : "";
    const filterQuery = state.filterQuery || "";
    const hlRegex = state.highlightRegex || null;
    let html = "";

    for (let i = startIdx; i < endIdx; i++) {
      const row = rows[i];
      const node = row.node;
      const padLeft = 8 + row.depth * 14;
      if (node.isDirectory) {
        const isExpanded = row.isExpanded;
        const arrow = `<span class="tree-arrow">▶</span>`;
        const icon = `<span class="tree-icon">${isExpanded ? "📂" : "📁"}</span>`;
        const nameHtml = this.highlightMatch(node.name, filterQuery, hlRegex);
        const countBadge = `<span class="tree-badge">${row.badgeCount}</span>`;
        html += `<div class="file-tree-item file-tree-folder ${isExpanded ? "expanded" : ""}" data-row-idx="${i}" data-path="${this.escape(node.path)}" style="padding-left: ${padLeft}px;">${arrow}${icon}<span class="file-tree-name" title="${this.escape(node.path)}">${nameHtml}</span>${countBadge}</div>`;
      } else {
        const isActive = activeRelPath && activeRelPath === node.path;
        const spacer = `<span class="tree-spacer"></span>`;
        const icon = this.getFileTreeIcon(node);
        const nameHtml = this.highlightMatch(node.name, filterQuery, hlRegex);
        const sizeStr = node.sizeStr || "";
        const sizeBadge = sizeStr ? `<span class="tree-size" style="font-size: 10px; color: var(--text-dim); margin-right: 2px;">${sizeStr}</span>` : "";
        const downloadBtn = node.file ? `<button type="button" class="btn-tree-download" title="下载此文件 (${sizeStr})">📥</button>` : "";
        html += `<div class="file-tree-item file-tree-file${isActive ? " active" : ""}" data-row-idx="${i}" data-path="${this.escape(node.path)}" style="padding-left: ${padLeft}px;">${spacer}<span class="tree-icon">${icon}</span><span class="file-tree-name" title="${this.escape(node.path)}">${nameHtml}</span>${sizeBadge}${downloadBtn}</div>`;
      }
    }

    viewport.innerHTML = html;
  },

  scrollFileTreeToPath(relPath) {
    const container = document.getElementById("file-tree-container");
    const state = this._fileTreeVirtualState;
    if (!container || !state || !state.rows) return;

    const ROW_HEIGHT = 28;
    const rows = state.rows;
    let targetIdx = -1;
    for (let i = 0; i < rows.length; i++) {
      if (!rows[i].node.isDirectory && rows[i].node.path === relPath) {
        targetIdx = i;
        break;
      }
    }

    if (targetIdx >= 0) {
      const viewH = container.clientHeight > 0 ? container.clientHeight : 600;
      const top = targetIdx * ROW_HEIGHT;
      const bottom = top + ROW_HEIGHT;
      const curTop = container.scrollTop || 0;
      if (top < curTop || bottom > curTop + viewH) {
        container.scrollTop = Math.max(0, top - Math.floor(viewH / 2) + Math.floor(ROW_HEIGHT / 2));
        this.renderFileTreeVirtualWindow(true);
      }
    }

    const viewport = container.querySelector?.(".file-tree-virtual-viewport");
    if (viewport) {
      viewport.querySelectorAll?.(".file-tree-file").forEach(el => {
        if (el.getAttribute("data-path") === relPath) {
          el.classList.add("active");
        } else {
          el.classList.remove("active");
        }
      });
    }
  },

  // 渲染层级目录树（固定行高虚拟滚动，支持 2w+ 文件秒级过滤与零卡顿浏览）
  renderFileTree(archiveID, files, filterQuery = "") {
    const container = document.getElementById("file-tree-container");
    if (!container) return;

    const statusEl = document.getElementById("browser-tree-filter-status");
    const trimmedFilter = (filterQuery || "").trim();

    if (!files || files.length === 0) {
      this._fileTreeVirtualState = null;
      if (statusEl) {
        statusEl.style.display = "none";
        statusEl.innerText = "";
      }
      container.innerHTML = `<div style="padding: 16px; color: var(--text-dim); text-align: center; font-size: 12px;">无文件列表</div>`;
      return;
    }

    if (!this.fileTreeRoot || this._fileTreeSourceFiles !== files) {
      this.fileTreeRoot = this.buildFileTree(files);
    }

    const { rows, matchedFileCount, totalFileCount } = this.computeVisibleTreeRows(this.fileTreeRoot, trimmedFilter);

    if (statusEl) {
      if (trimmedFilter) {
        statusEl.style.display = "flex";
        statusEl.innerText = matchedFileCount > 0
          ? `已匹配 ${matchedFileCount.toLocaleString()} / ${totalFileCount.toLocaleString()} 个文件（当前展示 ${rows.length.toLocaleString()} 项）`
          : `未找到包含 "${trimmedFilter}" 的文件或目录`;
      } else {
        statusEl.style.display = "none";
        statusEl.innerText = "";
      }
    }

    if (rows.length === 0) {
      this._fileTreeVirtualState = null;
      container.innerHTML = `<div style="padding: 16px; color: var(--text-dim); text-align: center; font-size: 12px;">${trimmedFilter ? "无匹配文件或目录" : "无文件列表"}</div>`;
      return;
    }

    const ROW_HEIGHT = 28;
    const totalHeight = rows.length * ROW_HEIGHT;

    let spacer = container.querySelector(".file-tree-virtual-spacer");
    let viewport = container.querySelector(".file-tree-virtual-viewport");
    if (!spacer || !viewport) {
      container.innerHTML = "";
      spacer = document.createElement("div");
      spacer.className = "file-tree-virtual-spacer";
      viewport = document.createElement("div");
      viewport.className = "file-tree-virtual-viewport";
      spacer.appendChild(viewport);
      container.appendChild(spacer);
    }
    spacer.style.height = `${totalHeight}px`;

    this._fileTreeVirtualState = {
      archiveID,
      filterQuery: trimmedFilter,
      highlightRegex: this.buildFileTreeHighlightRegex(trimmedFilter),
      rows,
      lastStart: -1,
      lastEnd: -1,
    };

    this.bindFileTreeEvents(container);
    this.renderFileTreeVirtualWindow(true);
  },

  // ================= 极速流式日志查看器 (无限下拉触底加载 + DOM滑动窗口防爆内存) =================

  // 加载具体文件内容 (支持跳转至指定行及高亮搜索词)
  async loadFileContent(archiveID, relPath, size = 0, targetLine = 0, highlightKeyword = "", startLine = 1, limit = 500, targetSubMatch = "") {
    this.isArchiveSearchTabActive = false;
    if (this._viewerLoadAbortCtrl) {
      try {
        this._viewerLoadAbortCtrl.abort();
      } catch (_) {}
      this._viewerLoadAbortCtrl = null;
    }
    this._viewerLoadEpoch = (this._viewerLoadEpoch || 0) + 1;
    const loadEpoch = this._viewerLoadEpoch;

    // 兼容重载：若第 6 个参数传入的是 string 类型的 targetSubMatch (如 loadFileContent(id, path, size, line, kw, core))
    if (typeof startLine === "string") {
      targetSubMatch = startLine;
      startLine = 1;
      limit = 500;
    }
    this.viewerTargetSubMatch = targetSubMatch || "";

    const isCsvFile = relPath.toLowerCase().endsWith(".csv");
    const btnToggleCsv = document.getElementById("btn-toggle-csv-view");
    const csvWrapper = document.getElementById("csv-viewer-wrapper");
    const panesContainer = document.getElementById("viewer-panes-container");
    const txtViewer = document.getElementById("viewer-content");
    const txtSearch = document.getElementById("viewer-search-bar");
    const headerEl = document.getElementById("file-viewer-header");
    if (headerEl) headerEl.style.display = "flex";
    const searchView = document.getElementById("viewer-search-view");

    if (searchView) searchView.style.display = "none";

    if (isCsvFile) {
      if (btnToggleCsv) {
        btnToggleCsv.style.display = "inline-flex";
        btnToggleCsv.innerHTML = `📄 切换至文本模式`;
        btnToggleCsv.className = "btn btn-secondary btn-sm";
      }
      if (csvWrapper) csvWrapper.style.display = "flex";
      if (panesContainer) panesContainer.style.display = "none";
      if (txtViewer) txtViewer.style.display = "none";
      if (txtSearch) txtSearch.style.display = "none";
      limit = 0; // 传入 0 表示全量读取 CSV，最高支持 10 万行，避免分页切片截断破坏表格
      startLine = 1;
    } else {
      if (btnToggleCsv) btnToggleCsv.style.display = "none";
      if (csvWrapper) csvWrapper.style.display = "none";
      if (panesContainer) panesContainer.style.display = "flex";
      if (txtViewer) {
        txtViewer.style.display = "flex";
        txtViewer.style.flexDirection = "column";
      }
      if (txtSearch) txtSearch.style.display = "flex";
      this.csvState.active = false;
    }

    this.viewerTargetLine = targetLine || 0;
    if (targetLine > 0) {
      startLine = Math.max(1, targetLine - 50);
      limit = Math.max(500, targetLine - startLine + 100);
    }

    const isTailRequest = typeof startLine === "number" && startLine < 0;
    const isDifferentFile = !this.currentViewingFile || this.currentViewingFile.archiveID !== archiveID || this.currentViewingFile.relPath !== relPath;
    if (isDifferentFile) {
      this.viewerJumpReturnLine = 0;
      const returnBtn = document.getElementById("btn-viewer-nav-return");
      if (returnBtn) returnBtn.style.display = "none";
    }
    if (isDifferentFile && !highlightKeyword) {
      this.viewerFileSearchHits = [];
      this.viewerFileSearchIndex = -1;
      this.viewerFilterSearchMatches = [];
      this.viewerFilterSearchMatchIdx = -1;
      this.viewerIsFilterMode = false;
      this.viewerLevelFilter = "ALL";
      document.querySelectorAll(".v-level-pill").forEach(p => {
        p.classList.toggle("active", p.id === "pill-level-all");
      });
      const kwInput = document.getElementById("viewer-search-kw");
      if (kwInput) {
        kwInput.value = "";
        kwInput.placeholder = "全文件搜索 (Enter 下一个, Shift+Enter 上一个)...";
      }
      const filterCheckbox = document.getElementById("viewer-search-filter-mode");
      if (filterCheckbox) filterCheckbox.checked = false;
      const filterKwInput = document.getElementById("viewer-filter-kw");
      if (filterKwInput) filterKwInput.value = "";
      const filterWrap = document.getElementById("viewer-filter-input-wrap");
      if (filterWrap) filterWrap.style.display = "none";
      const filterBadge = document.getElementById("viewer-filter-badge");
      if (filterBadge) filterBadge.style.display = "none";
      const navTopBtn = document.getElementById("btn-viewer-nav-top");
      if (navTopBtn) navTopBtn.title = "直达文件顶部 (Ctrl+Home)";
      const navBottomBtn = document.getElementById("btn-viewer-nav-bottom");
      if (navBottomBtn) navBottomBtn.title = "直达文件尾部 (Ctrl+End)";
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
    if (typeof this.renderViewerTabs === "function") {
      this.renderViewerTabs();
    }

    // 初始化流式与滑动窗口状态 (带 rAF 节流与固定行高加速，放宽上限保障原生流畅度)
    this.viewerStream = {
      loadedLines: [],          // 所有已加载的行纯文本
      baseStartLine: startLine, // loadedLines[0] 对应的实际文件行号
      renderedStartIdx: 0,      // DOM 当前第一个子节点在 loadedLines 中的下标
      topSpacerHeight: 0,       // 顶部被剪枝行的高度占位 (px)
      rowHeight: 22,            // 单行基准行高
      isLoadingMore: false,
      isLoadingPrev: false,     // 向上自动加载上一批状态锁
      hasMore: false,
      totalLines: 0,
      batchSize: 500,
      maxDomLines: 3000,        // 放宽至 3000 行，99% 日志阅读免剪枝，零白屏、原生丝滑
      pruneThreshold: 500,      // 每次剪枝或恢复的批次大小
    };
    this.currentFileLines = [];

    const viewer = document.getElementById("viewer-content");
    if (!viewer) return;
    viewer.innerHTML = `
      <div id="v-top-sentinel" class="v-sentinel v-sentinel-top" style="display: none;"></div>
      <div id="v-top-spacer" style="height: 0px; width: 100%; flex-shrink: 0;"></div>
      <div id="v-lines-container" style="display: flex; flex-direction: column; width: 100%;"></div>
      <div id="v-bottom-sentinel" class="v-sentinel">
        <span class="spinner-border spinner-border-sm" style="margin-right: 6px;"></span>正在读取日志文件内容...
      </div>
    `;
    viewer.scrollTop = 0;

    const statusBadge = document.getElementById("viewer-scroll-status");
    const ctrl = (typeof AbortController === "function") ? new AbortController() : null;
    if (ctrl) {
      this._viewerLoadAbortCtrl = ctrl;
    }
    let timedOut = false;
    const timeoutId = ctrl ? setTimeout(() => {
      timedOut = true;
      try {
        ctrl.abort();
      } catch (_) {}
    }, 30000) : null;

    const renderLoadError = (errMsg) => {
      this._lastFailedViewerLoad = { archiveID, relPath, size, targetLine, highlightKeyword, startLine, limit, targetSubMatch };
      const sentinel = document.getElementById("v-bottom-sentinel");
      if (sentinel) {
        sentinel.innerHTML = `<div style="display:flex; align-items:center; justify-content:center; gap:10px; flex-wrap:wrap; color: var(--danger);"><span>${this.escape(errMsg)}</span><button type="button" class="btn btn-secondary btn-xs" onclick="app.retryLastFileLoad()">🔄 重试读取</button></div>`;
      }
      if (statusBadge) statusBadge.style.display = "none";
    };

    try {
      const floatNav = document.getElementById("viewer-floating-nav");
      if (floatNav) floatNav.style.display = "inline-flex";
      const splitBtn = document.getElementById("btn-viewer-split");
      if (splitBtn) splitBtn.style.display = "inline-flex";

      const filepathEl = document.getElementById("viewer-filepath");
      if (filepathEl) filepathEl.innerText = relPath;
      const metaInitEl = document.getElementById("viewer-meta");
      if (metaInitEl) metaInitEl.innerText = size > 0 ? `大小: ${(size / 1024).toFixed(1)} KB` : "";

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

      const singleFileAiBtn = document.getElementById("btn-single-file-ai");
      if (singleFileAiBtn) {
        singleFileAiBtn.style.display = "inline-flex";
      }

      // 嗅探当前文件是否匹配自定义时序图表解析规则 (仅首次打开该文件且未指定行号/关键字/尾部跳转时自动展示图表)
      const shouldAutoOpenChart = (targetLine === 0 && !highlightKeyword && !targetSubMatch && !isTailRequest && isDifferentFile);
      if (typeof this.checkFileChartRule === "function") {
        this.checkFileChartRule(archiveID, relPath, shouldAutoOpenChart);
      }

      const contentURL = `/api/archives/${archiveID}/file-content?path=${encodeURIComponent(relPath)}&start_line=${startLine}&limit=${limit}`;
      const res = ctrl
        ? await this.api(contentURL, "GET", null, { signal: ctrl.signal })
        : await this.api(contentURL);
      if (loadEpoch !== this._viewerLoadEpoch) return;
      if (!res.ok) {
        renderLoadError(`读取文件失败: ${await res.text()}`);
        return;
      }
      const data = await res.json();
      if (loadEpoch !== this._viewerLoadEpoch) return;

      const lines = data.lines || [];
      if (typeof data.start_line === "number" && data.start_line > 0) {
        this.viewerStream.baseStartLine = data.start_line;
      } else if (this.viewerStream.baseStartLine < 1) {
        this.viewerStream.baseStartLine = 1;
      }
      this.viewerStream.loadedLines = lines;
      this.viewerStream.hasMore = !!data.has_more;
      this.currentFileLines = lines;

      // 提取文件总行数（优先服务端真实总行数，其次目录元信息，已达文件尾时可反推精确总行数）
      const fileItem = this.browserFiles ? this.browserFiles.find(f => f.relative_path === relPath) : null;
      let resolvedTotal = (data.total_lines && data.total_lines > 0)
        ? data.total_lines
        : ((fileItem && fileItem.line_count > 0) ? fileItem.line_count : 0);
      if (!resolvedTotal && !this.viewerStream.hasMore && lines.length > 0) {
        resolvedTotal = this.viewerStream.baseStartLine + lines.length - 1;
      }
      this.viewerStream.totalLines = resolvedTotal;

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
        if (isTailRequest) {
          const scrollToTail = () => {
            if (viewer) viewer.scrollTop = viewer.scrollHeight;
          };
          scrollToTail();
          if (typeof requestAnimationFrame === "function") requestAnimationFrame(scrollToTail);
          setTimeout(scrollToTail, 60);
        }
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

      // 更新左侧目录树中的高亮选中状态与视口定位（虚拟滚动 O(1) 视口内同步）
      if (typeof this.scrollFileTreeToPath === "function") {
        this.scrollFileTreeToPath(relPath);
      }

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

      // 如果有指定的高亮关键词，仅在未提供 targetLine 时自动启动全文搜索跳转；若已有绝对行号，则直接精确定位高亮
      if (highlightKeyword && targetLine <= 0) {
        const searchInput = document.getElementById("viewer-search-kw");
        if (searchInput && searchInput.value !== highlightKeyword) {
          searchInput.value = highlightKeyword;
          this.onViewerSearchInput();
        } else if (searchInput && searchInput.value === highlightKeyword) {
          const isCase = !!document.getElementById("viewer-search-case")?.checked;
          const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
          const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;
          const isFilter = !!document.getElementById("viewer-search-filter-mode")?.checked;
          this.executeViewerFileSearch(highlightKeyword, isCase, isRegex, isWholeWord, isFilter);
        }
      } else if (highlightKeyword && targetLine > 0) {
        const isCase = !!document.getElementById("viewer-search-case")?.checked;
        const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
        const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;
        this.applyViewerSearchHighlights(highlightKeyword, isCase, isRegex, isWholeWord);
        const targetEl = document.getElementById(`v-line-${targetLine}`);
        if (targetEl) {
          const markEl = targetEl.querySelector("mark.v-match");
          if (markEl) markEl.classList.add("v-match-active");
        }
        if (this.viewerFileSearchHits && this.viewerFileSearchHits.length > 0) {
          const counter = document.getElementById("viewer-search-counter");
          if (counter && this.viewerFileSearchIndex >= 0) {
            counter.innerText = `${this.viewerFileSearchIndex + 1} / ${(this.viewerSearchTotalHits || this.viewerFileSearchHits.length).toLocaleString()}`;
          }
        }
      }
    } catch (e) {
      if (loadEpoch !== this._viewerLoadEpoch) return;
      const errMsg = timedOut
        ? "读取文件超时（> 30s），请检查存储节点状态或点击重试"
        : `读取异常: ${(e && e.message) ? e.message : String(e)}`;
      renderLoadError(errMsg);
    } finally {
      if (timeoutId !== null) clearTimeout(timeoutId);
      if (ctrl && this._viewerLoadAbortCtrl === ctrl) {
        this._viewerLoadAbortCtrl = null;
      }
    }
  },

  retryLastFileLoad() {
    const args = this._lastFailedViewerLoad;
    if (!args || !args.archiveID || !args.relPath) return null;
    return this.loadFileContent(
      args.archiveID,
      args.relPath,
      args.size || 0,
      args.targetLine || 0,
      args.highlightKeyword || "",
      args.startLine || 1,
      args.limit !== undefined ? args.limit : 500,
      args.targetSubMatch || ""
    );
  },

  // 智能高精度日志级别识别器 (优先检测行首结构化标准标签 [INFO]/[WARN]/[ERR]，杜绝因消息体含 failed 导致误着色)
  detectLineLevel(text) {
    if (!text) return "v-level-info";
    const header = text.substring(0, 160);

    // 1. 优先提取由括号、分隔符或冒号界定的标准级别标签
    // 匹配形如 [INFO], [WARN], [ERR], [ERROR], [FATAL], <WARN>, |INFO|, INFO:, WARN: 等
    const headerMatch = header.match(/(?:\[|<|\||\b)(FATAL|CRITICAL|CRIT|EMERG|PANIC|ERROR|ERR|WARNING|WARN|INFO|NOTICE|DEBUG|TRACE)(?:\]|>|\||:|\b)/i);
    if (headerMatch) {
      const tag = headerMatch[1].toUpperCase();
      if (tag === "FATAL" || tag === "CRITICAL" || tag === "CRIT" || tag === "EMERG" || tag === "PANIC" || tag === "ERROR" || tag === "ERR") {
        return "v-level-error";
      }
      if (tag === "WARN" || tag === "WARNING") {
        return "v-level-warn";
      }
      return "v-level-info";
    }

    // 2. 匹配 Google glog 风格的行首级别 (如 I0603, W0603, E0603, F0603)
    const glogMatch = header.match(/^[ \t]*([IWEF])\d{4}\s/);
    if (glogMatch) {
      const ch = glogMatch[1];
      if (ch === 'E' || ch === 'F') return "v-level-error";
      if (ch === 'W') return "v-level-warn";
      return "v-level-info";
    }

    // 3. 匹配结构化日志 key-value 形式 (如 level=info, "level":"error")
    const kvMatch = header.match(/(?:level|lvl)["']?\s*[:=]\s*["']?(fatal|crit|error|err|warn|warning|info|debug|trace)/i);
    if (kvMatch) {
      const tag = kvMatch[1].toUpperCase();
      if (tag.startsWith("ERR") || tag.startsWith("CRIT") || tag.startsWith("FATAL")) return "v-level-error";
      if (tag.startsWith("WARN")) return "v-level-warn";
      return "v-level-info";
    }

    // 4. 若无明确头部标记，采用独立全词边界匹配（避免匹配 failed, current, transfer 等单词内的片段）
    const upper = text.toUpperCase();
    if (/\b(FATAL|CRITICAL|PANIC|EMERGENCY|ERROR)\b/.test(upper)) {
      return "v-level-error";
    }
    if (/\b(WARNING|WARN)\b/.test(upper)) {
      return "v-level-warn";
    }

    return "v-level-info";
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

    // 智能精准识别日志级别并添加专属样式与左侧装订边框
    const levelClass = this.detectLineLevel(text);
    lineDiv.classList.add(levelClass);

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

    const hasJsonLike = (text.includes("{") && text.includes("}")) || (text.includes("[") && text.includes("]"));
    const jsonBtnHtml = hasJsonLike
      ? `<button type="button" class="v-line-act-btn" onclick="event.stopPropagation(); app.toggleLineJsonPreview(this, ${lineNo})" title="格式化预览 JSON">{ }</button>`
      : "";

    lineDiv.innerHTML = `<span class="v-line-no" onclick="app.onLineNumberClick(event, ${lineNo})" title="点击复制当前行，Shift+点击连选多行">${lineNo}</span><span class="v-line-text">${textHtml}</span><span class="v-line-hover-actions"><button type="button" class="v-line-act-btn" onclick="event.stopPropagation(); app.onLineNumberClick(event, ${lineNo})" title="复制此行">📋</button><button type="button" class="v-line-act-btn" onclick="event.stopPropagation(); app.copyLineReference(${lineNo})" title="复制 文件路径:行号">🔗</button>${jsonBtnHtml}</span>`;
    return lineDiv;
  },

  // 更新查看器状态栏信息（已载入行数统计、位置百分比与双向哨兵提示）
  updateViewerStatusUI() {
    if (!this.viewerStream) return;
    const { baseStartLine, loadedLines, hasMore, totalLines, renderedStartIdx } = this.viewerStream;
    const container = document.getElementById("v-lines-container");
    const domCount = container ? container.children.length : 0;
    const startNo = baseStartLine + renderedStartIdx;
    const endNo = domCount > 0 ? (startNo + domCount - 1) : startNo;
    const totalLoaded = loadedLines.length;

    let totalStr = "";
    if (totalLines > 0) {
      const pct = Math.min(100, Math.max(0, Math.round((endNo / totalLines) * 100)));
      totalStr = ` (共 ${totalLines.toLocaleString()} 行 · ${pct}%)`;
    }
    const metaEl = document.getElementById("viewer-meta");
    if (metaEl) {
      metaEl.innerText = `已载入 ${totalLoaded.toLocaleString()} 行 · 视口第 ${startNo.toLocaleString()} ~ ${endNo.toLocaleString()} 行${totalStr}`;
    }

    const topSentinel = document.getElementById("v-top-sentinel");
    if (topSentinel) {
      if (baseStartLine > 1 && renderedStartIdx === 0) {
        topSentinel.style.display = "flex";
        topSentinel.innerHTML = `<span style="color: var(--text-muted); font-size: 11px;">⬆ 顶部还有 ${(baseStartLine - 1).toLocaleString()} 行更早日志，上滑自动加载</span>`;
      } else {
        topSentinel.style.display = "none";
      }
    }

    const statusBadge = document.getElementById("viewer-scroll-status");
    const sentinel = document.getElementById("v-bottom-sentinel");

    if (!hasMore) {
      if (baseStartLine > 1) {
        if (statusBadge) {
          statusBadge.style.display = "inline-flex";
          statusBadge.className = "badge badge-success";
          statusBadge.innerText = "已定位至文件尾部";
        }
        if (sentinel) {
          const totalTailStr = totalLines > 0 ? `，全文共 ${totalLines.toLocaleString()} 行` : "";
          sentinel.innerHTML = `<span style="color: var(--text-dim); font-size: 11px;">✔ 已到达文件尾部 (当前窗口 第 ${startNo.toLocaleString()} ~ ${endNo.toLocaleString()} 行${totalTailStr})</span>`;
        }
      } else {
        if (statusBadge) {
          statusBadge.style.display = "inline-flex";
          statusBadge.className = "badge badge-success";
          statusBadge.innerText = "已加载全部内容";
        }
        if (sentinel) {
          sentinel.innerHTML = `<span style="color: var(--text-dim); font-size: 11px;">✔ 已到达文件尾部，全部日志已就绪 (共 ${totalLoaded.toLocaleString()} 行)</span>`;
        }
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
    if (!viewer || !this.currentViewingFile) return;

    const { scrollTop, clientHeight, scrollHeight } = viewer;

    // 0. 过滤模式下的双向触底/触顶自动加载更多匹配行
    if (this.viewerIsFilterMode) {
      if (this.viewerFilterStream) {
        // 向下触底：自动流式加载下一批匹配行
        if (scrollHeight - (scrollTop + clientHeight) < 400) {
          if (!this.viewerFilterStream.isLoadingNext && this.viewerFilterStream.renderedEndIdx < this.viewerFilterStream.totalHits) {
            this.loadNextBatchFilteredLines();
          }
        }
        // 向上触顶：若顶部存在垫片或剪枝行，自动流式恢复加载上一批
        const distFromTop = scrollTop - (this.viewerFilterStream.topSpacerHeight || 0);
        if (distFromTop < 400 && this.viewerFilterStream.renderedStartIdx > 0) {
          if (!this.viewerFilterStream.isLoadingPrev) {
            this.loadPrevBatchFilteredLines();
          }
        }
      }
      return;
    }

    if (!this.viewerStream) return;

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

    // 4. 触顶检测与自动拉取上一批日志 (向上滚动自动翻页加载)
    if (scrollTop < 400 && this.viewerStream.renderedStartIdx === 0) {
      if (!this.viewerStream.isLoadingPrev && this.viewerStream.baseStartLine > 1) {
        this.loadPrevBatchLines();
      }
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
        if (!this.viewerStream.hasMore) {
          this.viewerStream.totalLines = Math.max(
            this.viewerStream.totalLines || 0,
            this.viewerStream.baseStartLine + this.viewerStream.loadedLines.length - 1
          );
        }

        // 剪枝检查
        if (container.children.length > this.viewerStream.maxDomLines) {
          this.pruneTopDomLines();
        }

        this.updateViewerStatusUI();

        // 若有活跃搜索词，更新高亮
        if (document.getElementById("viewer-search-kw")?.value) {
          const isCase = !!document.getElementById("viewer-search-case")?.checked;
          const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
          const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;
          this.applyViewerSearchHighlights(document.getElementById("viewer-search-kw").value, isCase, isRegex, isWholeWord);
        }
      } else {
        this.viewerStream.hasMore = false;
        this.viewerStream.totalLines = Math.max(
          this.viewerStream.totalLines || 0,
          this.viewerStream.baseStartLine + this.viewerStream.loadedLines.length - 1
        );
        this.updateViewerStatusUI();
      }
    } catch (e) {
      if (sentinel) sentinel.innerHTML = `<span style="color: var(--danger);">自动加载异常: ${this.escape(e.message)}</span>`;
    } finally {
      this.viewerStream.isLoadingMore = false;
    }
  },

  // 向上滚动时自动拉取上一批日志行 (无缝向上翻页加载)
  async loadPrevBatchLines() {
    if (!this.viewerStream || this.viewerStream.isLoadingPrev || this.viewerStream.baseStartLine <= 1) return;
    this.viewerStream.isLoadingPrev = true;

    const topSentinel = document.getElementById("v-top-sentinel");
    if (topSentinel && topSentinel.style.display !== "none") {
      topSentinel.innerHTML = `<span class="spinner-border spinner-border-sm" style="margin-right: 6px;"></span>正在自动加载更早日志...`;
    }

    const prevStartLine = Math.max(1, this.viewerStream.baseStartLine - this.viewerStream.batchSize);
    const limit = this.viewerStream.baseStartLine - prevStartLine;
    if (limit <= 0) {
      this.viewerStream.isLoadingPrev = false;
      return;
    }

    try {
      const res = await this.api(`/api/archives/${this.currentViewingFile.archiveID}/file-content?path=${encodeURIComponent(this.currentViewingFile.relPath)}&start_line=${prevStartLine}&limit=${limit}`);
      if (!res.ok) {
        this.updateViewerStatusUI();
        return;
      }
      const data = await res.json();
      const newLines = data.lines || [];
      if (newLines.length > 0) {
        const viewer = document.getElementById("viewer-content");
        const container = document.getElementById("v-lines-container");
        if (!container || !viewer) return;

        const fragment = document.createDocumentFragment();
        for (let i = 0; i < newLines.length; i++) {
          const lineNo = prevStartLine + i;
          const lineDiv = this.createLineElement(lineNo, newLines[i], 0);
          fragment.appendChild(lineDiv);
        }

        const oldScrollHeight = viewer.scrollHeight;
        const oldScrollTop = viewer.scrollTop;

        container.insertBefore(fragment, container.firstChild);

        // 平滑补偿滚动条高度偏移，用户视野保持纹丝不动、无任何闪烁
        const addedHeight = viewer.scrollHeight - oldScrollHeight;
        viewer.scrollTop = oldScrollTop + addedHeight;

        this.viewerStream.baseStartLine = prevStartLine;
        this.viewerStream.loadedLines = newLines.concat(this.viewerStream.loadedLines);
        this.currentFileLines = this.viewerStream.loadedLines;

        this.updateViewerStatusUI();

        // 若有活跃搜索词，更新高亮
        if (document.getElementById("viewer-search-kw")?.value) {
          const isCase = !!document.getElementById("viewer-search-case")?.checked;
          const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
          const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;
          this.applyViewerSearchHighlights(document.getElementById("viewer-search-kw").value, isCase, isRegex, isWholeWord);
        }
      }
    } catch (e) {
      console.error("向上自动翻页加载日志失败:", e);
    } finally {
      if (this.viewerStream) {
        this.viewerStream.isLoadingPrev = false;
      }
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
    const counter = document.getElementById("viewer-search-counter");

    if (this.viewerIsFilterMode) {
      this.applyInFilterSearch(keyword, isCase, isRegex, isWholeWord);
      return;
    }

    if (!keyword) {
      this.viewerFileSearchHits = [];
      this.viewerFileSearchIndex = -1;
      if (counter) counter.innerText = "0 / 0";
      this.clearViewerDOMHighlights();
      return;
    }

    if (counter) {
      counter.innerHTML = `<span class="spinner-border spinner-border-sm" style="width: 10px; height: 10px; border-width: 1.5px;"></span> 全文搜...`;
    }

    this.viewerSearchDebounceTimer = setTimeout(() => {
      this.executeViewerFileSearch(keyword, isCase, isRegex, isWholeWord, false);
    }, 300);
  },

  // 智能推导时间搜索备选关键词 (12小时制/24小时制互转、补零容错)
  getAlternateTimeKeywords(kw) {
    if (!kw) return [];
    const m = kw.trim().match(/^(\d{1,2}):(\d{2}):(\d{2})$/);
    if (!m) return [];
    const h = parseInt(m[1], 10);
    const mm = m[2];
    const ss = m[3];
    const alts = [];

    if (h >= 12) {
      // 24小时制的下午/晚上 -> 尝试 12小时制 (两位补零与不补零)
      const h12 = (h % 12 === 0) ? 12 : (h % 12);
      alts.push(`${String(h12).padStart(2, "0")}:${mm}:${ss}`);
      alts.push(`${h12}:${mm}:${ss}`);
    } else {
      // 当前 h < 12:
      // 1. 尝试 24小时制的下午 (h + 12)
      alts.push(`${String(h + 12).padStart(2, "0")}:${mm}:${ss}`);
      // 2. 若当前是 0 点，对应 12小时制的 12:xx:xx
      if (h === 0) {
        alts.push(`12:${mm}:${ss}`);
      }
      // 3. 对应不补零的形式 (如 04:20:10 -> 4:20:10) 或补零形式 (4:20:10 -> 04:20:10)
      alts.push(`${h}:${mm}:${ss}`);
      alts.push(`${String(h).padStart(2, "0")}:${mm}:${ss}`);
    }
    return [...new Set(alts)].filter(a => a !== kw);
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
        page_size: 5000,
        context_lines: 0
      };

      const res = await this.api("/api/search", "POST", payload, { signal: this.viewerSearchAbortCtrl.signal });
      if (!res.ok) {
        if (counter) counter.innerText = "搜索失败";
        return;
      }
      const data = await res.json();
      const initialHits = data.hits || [];
      this.viewerSearchTotalHits = data.total_hits || initialHits.length;
      this.viewerSearchLoadedPage = 1;
      this.viewerSearchPageSize = 5000;
      this.viewerIsFilterMode = isFilter;

      this.viewerSearchParams = {
        archiveID: this.currentViewingFile.archiveID,
        relPath: this.currentViewingFile.relPath,
        keyword: keyword || "",
        level: (lvl && lvl !== "ALL") ? lvl : "ALL",
        is_regex: isRegex,
        case_sensitive: isCase,
        whole_word: isWholeWord,
        context_lines: 0
      };

      this.viewerSearchPageMap = new Map();
      this.viewerSearchPageMap.set(1, initialHits);

      this.viewerFileSearchHits = new Array(this.viewerSearchTotalHits);
      for (let i = 0; i < initialHits.length; i++) {
        this.viewerFileSearchHits[i] = initialHits[i];
      }
      this.viewerFileAllHits = this.viewerFileSearchHits;

      // 若未搜到且关键词为纯时间格式，自动尝试 12h/24h 备选格式重试检索
      if (initialHits.length === 0 && !isRegex && !isFilter && !keyword.includes("&&") && !keyword.includes(" | ")) {
        const altKws = this.getAlternateTimeKeywords(keyword);
        for (const altKw of altKws) {
          payload.keyword = altKw;
          const altRes = await this.api("/api/search", "POST", payload, { signal: this.viewerSearchAbortCtrl.signal });
          if (altRes.ok) {
            const altData = await altRes.json();
            if (altData.hits && altData.hits.length > 0) {
              const altHits = altData.hits;
              this.viewerSearchTotalHits = altData.total_hits || altHits.length;
              this.viewerSearchLoadedPage = 1;
              this.viewerSearchParams.keyword = altKw;
              this.viewerSearchPageMap = new Map();
              this.viewerSearchPageMap.set(1, altHits);

              this.viewerFileSearchHits = new Array(this.viewerSearchTotalHits);
              for (let i = 0; i < altHits.length; i++) {
                this.viewerFileSearchHits[i] = altHits[i];
              }
              this.viewerFileAllHits = this.viewerFileSearchHits;

              keyword = altKw;
              const input = document.getElementById("viewer-search-kw");
              if (input) input.value = altKw;
              break;
            }
          }
        }
      }

      if (this.viewerFileAllHits.length === 0) {
        this.viewerFileSearchIndex = -1;
        this.viewerSearchTotalHits = 0;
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
        const foundIdx = this.viewerFileAllHits.findIndex(h => h.line_number >= this.viewerTargetLine);
        if (foundIdx !== -1) {
          activeIndex = foundIdx;
        }
        this.viewerTargetLine = 0;
      } else if (this.viewerTargetSubMatch) {
        // 如果指定了二次子匹配项 (如 CPU 核心 "cpu37" / "37" 或设备名)
        const sub = this.viewerTargetSubMatch.trim();
        const numPart = sub.toLowerCase().startsWith("cpu") ? sub.substring(3).trim() : sub;
        let subRegex;
        if (/^\d+$/.test(numPart)) {
          subRegex = new RegExp(`(?:\\s|^)(?:cpu)?0*${numPart}(?:\\s|:|$|\\b)`, "i");
        } else {
          subRegex = new RegExp(`(?:\\s|^)${this.escapeRegex(sub)}(?:\\s|:|$|\\b)`, "i");
        }
        const foundIdx = this.viewerFileAllHits.findIndex(h => subRegex.test(h.content || h.line_content || ""));
        if (foundIdx !== -1) {
          activeIndex = foundIdx;
        }
        this.viewerTargetSubMatch = "";
      } else if (!isFilter && this.viewerStream) {
        // 常规连续模式下，优先定位到当前视口可见区域或紧随其后的第一个匹配项
        const currentTopLine = this.viewerStream.baseStartLine + (this.viewerStream.renderedStartIdx || 0);
        const nextHitIdx = this.viewerFileAllHits.findIndex(h => h.line_number >= currentTopLine);
        if (nextHitIdx !== -1) {
          activeIndex = nextHitIdx;
        }
      }
      this.viewerFileSearchIndex = activeIndex;

      const totalDisplay = `${(this.viewerSearchTotalHits || this.viewerFileAllHits.length).toLocaleString()}`;
      if (counter) {
        counter.innerText = `${activeIndex + 1} / ${totalDisplay}`;
      }

      if (isFilter) {
        // 过滤模式：采用双向滑动虚拟切片窗口，DOM 始终保持约 200~400 行，杜绝长任务卡顿
        const batchSize = 200;
        this.viewerFilterStream = {
          renderedStartIdx: 0,
          renderedEndIdx: Math.min(batchSize, this.viewerFileAllHits.length),
          batchSize: batchSize,
          maxDomLines: 600,
          topSpacerHeight: 0,
          rowHeight: 22,
          totalHits: this.viewerSearchTotalHits || this.viewerFileAllHits.length,
          isLoadingNext: false,
          isLoadingPrev: false,
          keyword,
          level: lvl,
          isCase,
          isRegex,
          isWholeWord
        };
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

  onViewerFilterInput() {
    clearTimeout(this.viewerFilterDebounceTimer);
    this.viewerFilterDebounceTimer = setTimeout(() => {
      this.executeViewerFileFilter();
    }, 300);
  },

  onViewerFilterKeydown(event) {
    if (event.key === "Enter") {
      event.preventDefault();
      clearTimeout(this.viewerFilterDebounceTimer);
      this.executeViewerFileFilter();
    }
  },

  clearViewerFilter() {
    const input = document.getElementById("viewer-filter-kw");
    if (input) input.value = "";
    this.executeViewerFileFilter();
  },

  onViewerFilterModeChange() {
    const isFilter = !!document.getElementById("viewer-search-filter-mode")?.checked;
    const filterWrap = document.getElementById("viewer-filter-input-wrap");
    const searchInput = document.getElementById("viewer-search-kw");
    const filterInput = document.getElementById("viewer-filter-kw");

    this.viewerIsFilterMode = isFilter;

    if (isFilter) {
      if (filterWrap) filterWrap.style.display = "inline-flex";
      if (searchInput) {
        searchInput.placeholder = "在过滤行中搜索 (支持 && 级联、 | 或匹配, Enter 下一个)...";
      }

      if (filterInput && !filterInput.value) {
        filterInput.focus();
      }

      this.updateViewerFilterBanner();
      this.executeViewerFileFilter();
    } else {
      // 取消过滤模式：恢复常规连续滚动日志视图
      if (filterWrap) filterWrap.style.display = "none";
      if (searchInput) {
        searchInput.placeholder = "全文件搜索 (支持 && 级联、 | 或匹配, Enter 下一个)...";
      }
      this.viewerLevelFilter = "ALL";
      document.querySelectorAll(".v-level-pill").forEach(p => {
        p.classList.toggle("active", p.id === "pill-level-all");
      });
      this.viewerFilterSearchMatches = [];
      this.viewerFilterSearchMatchIdx = -1;
      this.updateViewerFilterBanner();

      let jumpLine = 1;
      const hits = this.viewerFileAllHits || this.viewerFileSearchHits;
      if (hits && this.viewerFileSearchIndex >= 0 && this.viewerFileSearchIndex < hits.length) {
        jumpLine = hits[this.viewerFileSearchIndex].line_number;
      }
      const searchKw = (searchInput ? searchInput.value : "").trim();
      if (this.currentViewingFile) {
        this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size, jumpLine, searchKw);
      }
    }
  },

  setViewerSearchMode(isFilter) {
    const cb = document.getElementById("viewer-search-filter-mode");
    if (cb) {
      cb.checked = !!isFilter;
    }
    this.onViewerFilterModeChange();
  },

  resetViewerFilterMode() {
    const filterInput = document.getElementById("viewer-filter-kw");
    if (filterInput) filterInput.value = "";
    this.viewerLevelFilter = "ALL";
    document.querySelectorAll(".v-level-pill").forEach(p => {
      p.classList.toggle("active", p.id === "pill-level-all");
    });
    const cb = document.getElementById("viewer-search-filter-mode");
    if (cb) cb.checked = false;
    this.onViewerFilterModeChange();
  },

  updateViewerFilterBanner() {
    const isFilter = !!this.viewerIsFilterMode;
    const btnHighlight = document.getElementById("btn-mode-highlight");
    const btnFilter = document.getElementById("btn-mode-filter");
    if (btnHighlight) btnHighlight.classList.toggle("active", !isFilter);
    if (btnFilter) btnFilter.classList.toggle("active", isFilter);

    const navTopBtn = document.getElementById("btn-viewer-nav-top");
    if (navTopBtn) {
      navTopBtn.title = isFilter ? "跳到首条匹配行 (Ctrl+Home)" : "直达文件顶部 (Ctrl+Home)";
    }
    const navBottomBtn = document.getElementById("btn-viewer-nav-bottom");
    if (navBottomBtn) {
      navBottomBtn.title = isFilter ? "跳到末条匹配行 (Ctrl+End)" : "直达文件尾部 (Ctrl+End)";
    }

    const banner = document.getElementById("viewer-filter-status-banner");
    const textEl = document.getElementById("viewer-filter-status-text");
    if (!banner) return;
    if (!isFilter) {
      banner.style.display = "none";
      return;
    }
    const lvl = this.viewerLevelFilter && this.viewerLevelFilter !== "ALL" ? `级别=${this.viewerLevelFilter}` : "";
    const kw = (document.getElementById("viewer-filter-kw")?.value || "").trim();
    const parts = [lvl, kw ? `关键字="${kw}"` : ""].filter(Boolean);
    if (textEl) {
      textEl.innerText = parts.length > 0
        ? `🔎 过滤模式生效中（${parts.join(" · ")}），仅展示匹配日志行`
        : "🔎 过滤模式生效中，请输入过滤关键字或选择上方日志级别";
    }
    banner.style.display = "flex";
  },

  async executeViewerFileFilter() {
    if (!this.currentViewingFile) return;

    const filterInput = document.getElementById("viewer-filter-kw");
    const filterKw = (filterInput ? filterInput.value : "").trim();
    const lvl = this.viewerLevelFilter || "ALL";

    const badge = document.getElementById("viewer-filter-badge");
    const counter = document.getElementById("viewer-search-counter");

    // 若无过滤词且级别为 ALL，提示用户输入
    if (!filterKw && lvl === "ALL") {
      this.viewerFileAllHits = [];
      this.viewerFileSearchHits = [];
      this.viewerFilterSearchMatches = [];
      this.viewerFilterSearchMatchIdx = -1;
      if (badge) badge.style.display = "none";
      if (counter) counter.innerText = "0 / 0";
      const viewer = document.getElementById("viewer-content");
      if (viewer) {
        viewer.innerHTML = `
          <div style="text-align: center; color: var(--text-dim); padding: 50px 20px; font-size: 13px;">
            🔍 过滤模式已开启，请在上方输入过滤关键词或点击级别药丸以筛选日志行
          </div>
        `;
      }
      return;
    }

    if (badge) {
      badge.style.display = "inline-block";
      badge.innerText = "过滤中...";
    }

    if (this.viewerFilterAbortCtrl) {
      this.viewerFilterAbortCtrl.abort();
    }
    this.viewerFilterAbortCtrl = new AbortController();

    try {
      const payload = {
        archive_id: this.currentViewingFile.archiveID,
        file_path: this.currentViewingFile.relPath,
        keyword: filterKw,
        level: (lvl && lvl !== "ALL") ? lvl : "ALL",
        is_regex: false,
        case_sensitive: false,
        whole_word: false,
        page: 1,
        page_size: 5000,
        context_lines: 0
      };

      const res = await this.api("/api/search", "POST", payload, { signal: this.viewerFilterAbortCtrl.signal });
      if (!res.ok) {
        if (badge) badge.innerText = "过滤失败";
        return;
      }
      const data = await res.json();
      const initialHits = data.hits || [];
      this.viewerSearchTotalHits = data.total_hits || initialHits.length;
      this.viewerSearchLoadedPage = 1;
      this.viewerSearchPageSize = 5000;
      this.viewerIsFilterMode = true;

      this.viewerSearchParams = {
        archiveID: this.currentViewingFile.archiveID,
        relPath: this.currentViewingFile.relPath,
        keyword: filterKw,
        level: (lvl && lvl !== "ALL") ? lvl : "ALL",
        is_regex: false,
        case_sensitive: false,
        whole_word: false,
        context_lines: 0
      };

      this.viewerSearchPageMap = new Map();
      this.viewerSearchPageMap.set(1, initialHits);

      this.viewerFileSearchHits = new Array(this.viewerSearchTotalHits);
      for (let i = 0; i < initialHits.length; i++) {
        this.viewerFileSearchHits[i] = initialHits[i];
      }
      this.viewerFileAllHits = this.viewerFileSearchHits;

      if (badge) {
        badge.innerText = `共 ${(this.viewerSearchTotalHits || this.viewerFileAllHits.length).toLocaleString()} 行`;
      }

      if (this.viewerFileAllHits.length === 0) {
        this.viewerFileSearchIndex = -1;
        this.viewerSearchTotalHits = 0;
        this.viewerFilterSearchMatches = [];
        this.viewerFilterSearchMatchIdx = -1;
        if (counter) counter.innerText = "0 / 0";
        const viewer = document.getElementById("viewer-content");
        if (viewer) {
          const desc = filterKw ? `包含 “${this.escape(filterKw)}”` : `级别为 ${this.escape(lvl)}`;
          viewer.innerHTML = `
            <div style="text-align: center; color: var(--text-dim); padding: 50px 20px; font-size: 13px;">
              🔍 全文件未匹配到任何 ${desc} 的日志行
            </div>
          `;
        }
        return;
      }

      const batchSize = 200;
      this.viewerFilterStream = {
        renderedStartIdx: 0,
        renderedEndIdx: Math.min(batchSize, this.viewerFileAllHits.length),
        batchSize: batchSize,
        maxDomLines: 600,
        topSpacerHeight: 0,
        rowHeight: 22,
        totalHits: this.viewerSearchTotalHits || this.viewerFileAllHits.length,
        isLoadingNext: false,
        isLoadingPrev: false,
        keyword: filterKw,
        level: lvl
      };

      this.renderViewerFilteredLines(filterKw);

      // 检查二次搜索框是否有内容，有则自动执行行内二次检索
      const searchInput = document.getElementById("viewer-search-kw");
      const searchKw = (searchInput ? searchInput.value : "").trim();
      const isCase = !!document.getElementById("viewer-search-case")?.checked;
      const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
      const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;
      if (searchKw) {
        this.applyInFilterSearch(searchKw, isCase, isRegex, isWholeWord);
      } else {
        if (counter) counter.innerText = `共 ${(this.viewerSearchTotalHits || this.viewerFileAllHits.length).toLocaleString()} 行`;
      }
    } catch (e) {
      if (e.name === 'AbortError') return;
      if (badge) badge.innerText = "过滤异常";
    }
  },

  applyInFilterSearch(searchKw, isCase, isRegex, isWholeWord) {
    const hits = this.viewerFileAllHits || [];
    const counter = document.getElementById("viewer-search-counter");
    const totalFiltered = this.viewerSearchTotalHits || (hits ? hits.length : 0);

    if (totalFiltered === 0) {
      this.viewerFilterSearchMatches = [];
      this.viewerFilterSearchMatchIdx = -1;
      if (counter) counter.innerText = "0 / 0";
      return;
    }

    if (!searchKw) {
      this.viewerFilterSearchMatches = [];
      this.viewerFilterSearchMatchIdx = -1;
      if (counter) counter.innerText = `共 ${totalFiltered.toLocaleString()} 行`;
      if (this.viewerFilterStream) {
        this.renderFilteredWindow(this.viewerFilterStream.renderedStartIdx, this.viewerFilterStream.renderedEndIdx, -1);
      }
      return;
    }

    // 内存级极速扫描 (支持 && 级联过滤与 | 或匹配，严格防御稀疏数组空洞)
    const matches = [];
    try {
      for (let i = 0; i < hits.length; i++) {
        if (hits[i] && hits[i].content && this.matchTextWithSearchQuery(hits[i].content, searchKw, isCase, isRegex, isWholeWord)) {
          matches.push(i);
        }
      }
    } catch (e) {
      if (counter) counter.innerText = "正则错误";
      return;
    }
    this.viewerFilterSearchMatches = matches;

    if (matches.length > 0) {
      this.viewerFilterSearchMatchIdx = 0;
      if (counter) {
        counter.innerText = `1 / ${matches.length.toLocaleString()}`;
      }
      this.jumpToFilteredIndex(matches[0]);
    } else {
      this.viewerFilterSearchMatchIdx = -1;
      if (counter) {
        counter.innerText = "0 / 0 (无匹配)";
      }
      if (this.viewerFilterStream) {
        this.renderFilteredWindow(this.viewerFilterStream.renderedStartIdx, this.viewerFilterStream.renderedEndIdx, -1);
      }
    }
  },

  parseSearchQueryExpression(keyword, isRegex = false) {
    const raw = String(keyword || "").trim();
    if (!raw) return { mode: "EMPTY", terms: [] };
    if (isRegex) return { mode: "REGEX", terms: [raw] };
    if (raw.includes("&&")) {
      const terms = raw.split("&&").map(s => s.trim()).filter(Boolean);
      return { mode: terms.length > 1 ? "AND" : "SINGLE", terms };
    }
    if (raw.includes(" | ")) {
      const terms = raw.split(" | ").map(s => s.trim()).filter(Boolean);
      return { mode: terms.length > 1 ? "OR" : "SINGLE", terms };
    }
    return { mode: "SINGLE", terms: [raw] };
  },

  buildSearchHighlightRegex(keyword, isCase = false, isRegex = false, isWholeWord = false) {
    const { terms } = this.parseSearchQueryExpression(keyword, isRegex);
    if (!terms || terms.length === 0) return null;
    try {
      let pattern = isRegex
        ? String(keyword || "").trim()
        : terms.map(t => this.escapeRegex(t)).join("|");
      if (!pattern) return null;
      if (!isRegex && terms.length > 1) {
        pattern = `(?:${pattern})`;
      }
      if (isWholeWord) {
        pattern = `\\b(?:${pattern})\\b`;
      }
      return new RegExp(`(${pattern})`, isCase ? "g" : "gi");
    } catch (e) {
      return null;
    }
  },

  matchTextWithSearchQuery(text, keyword, isCase = false, isRegex = false, isWholeWord = false) {
    const { mode, terms } = this.parseSearchQueryExpression(keyword, isRegex);
    if (!terms || terms.length === 0) return false;
    const makeReg = (term, asRegex) => {
      let pattern = asRegex ? term : this.escapeRegex(term);
      if (isWholeWord) pattern = `\\b(?:${pattern})\\b`;
      return new RegExp(pattern, isCase ? "" : "i");
    };
    if (mode === "REGEX" || mode === "SINGLE") {
      return makeReg(terms[0], mode === "REGEX").test(text);
    }
    if (mode === "AND") {
      return terms.every(t => makeReg(t, false).test(text));
    }
    if (mode === "OR") {
      return terms.some(t => makeReg(t, false).test(text));
    }
    return false;
  },

  getFilterAndSearchRegexes() {
    const filterInput = document.getElementById("viewer-filter-kw");
    const filterKw = (filterInput ? filterInput.value : "").trim();
    const filterReg = filterKw ? this.buildSearchHighlightRegex(filterKw, false, false, false) : null;

    const searchInput = document.getElementById("viewer-search-kw");
    const searchKw = (searchInput ? searchInput.value : "").trim();
    const isCase = !!document.getElementById("viewer-search-case")?.checked;
    const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
    const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;
    const searchReg = searchKw ? this.buildSearchHighlightRegex(searchKw, isCase, isRegex, isWholeWord) : null;

    return { filterReg, searchReg };
  },

  createFilteredLineElement(h, idx, filterReg, searchReg, isCurrentSearchHit) {
    let replacedText = this.escape(h.content);
    if (filterReg) {
      filterReg.lastIndex = 0;
      replacedText = replacedText.replace(filterReg, '<mark class="v-filter-match">$1</mark>');
    }
    if (searchReg) {
      searchReg.lastIndex = 0;
      const matchClass = isCurrentSearchHit ? "v-match v-match-active" : "v-match";
      replacedText = replacedText.replace(searchReg, `<mark class="${matchClass}">$1</mark>`);
    }

    const isHighlight = isCurrentSearchHit || ((!this.viewerFilterSearchMatches || this.viewerFilterSearchMatches.length === 0) && idx === this.viewerFileSearchIndex);
    const levelClass = this.detectLineLevel(h.content || "");

    const div = document.createElement("div");
    div.className = `v-line ${levelClass} ${isHighlight ? 'v-line-highlight' : ''}`;
    div.id = `v-filter-line-${h.line_number}`;
    div.dataset.line = h.line_number;
    div.onclick = () => app.selectFilteredLine(idx);
    div.innerHTML = `
      <span class="v-line-no" onclick="event.stopPropagation(); app.onLineNumberClick(event, ${h.line_number})" title="点击复制当前行，Shift+点击连选多行">${h.line_number}</span>
      <span class="v-line-text">${replacedText}</span>
      <span class="v-filter-ctx-btn" onclick="event.stopPropagation(); app.toggleInlineFilterContext(this, ${h.line_number})" title="在当前过滤结果中原位展开前后 3 行上下文">±3行</span>
      <span class="v-filter-ctx-btn" onclick="event.stopPropagation(); app.exitFilterAndJumpToLine(${h.line_number})" title="退出过滤模式并在连续日志中定位到此行">🔍 上下文</span>
    `;
    return div;
  },

  async toggleInlineFilterContext(btnEl, lineNo) {
    const lineDiv = btnEl ? btnEl.closest(".v-line") : document.getElementById(`v-filter-line-${lineNo}`);
    if (!lineDiv || !this.currentViewingFile) return;

    const nextEl = lineDiv.nextElementSibling;
    if (nextEl && nextEl.classList.contains("v-inline-ctx-block") && nextEl.dataset.line === String(lineNo)) {
      nextEl.remove();
      if (btnEl) btnEl.innerText = "±3行";
      return;
    }

    const offset = Math.max(0, lineNo - 4);
    const limit = 7;
    try {
      const params = new URLSearchParams({
        archive_id: this.currentViewingFile.archiveID,
        path: this.currentViewingFile.relPath,
        offset: String(offset),
        limit: String(limit)
      });
      const res = await this.api(`/api/files/content?${params.toString()}`);
      const lines = (res && Array.isArray(res.lines)) ? res.lines : [];
      if (lines.length === 0) return;

      const block = document.createElement("div");
      block.className = "v-inline-ctx-block";
      block.dataset.line = String(lineNo);
      block.innerHTML = lines.map((txt, idx) => {
        const curNo = offset + idx + 1;
        const isTarget = curNo === lineNo;
        return `<div class="v-inline-ctx-row${isTarget ? " target" : ""}"><span class="v-inline-ctx-no">${curNo}</span><span>${this.escape(txt)}</span></div>`;
      }).join("");
      lineDiv.insertAdjacentElement("afterend", block);
      if (btnEl) btnEl.innerText = "收起±3";
    } catch (e) {
      if (this.toastError) this.toastError(`加载上下文失败: ${e.message}`);
    }
  },

  extractFormattedJson(text) {
    if (!text) return null;
    for (let i = 0; i < text.length; i++) {
      const ch = text[i];
      if (ch !== "{" && ch !== "[") continue;
      const candidate = text.slice(i).trim();
      try {
        const parsed = JSON.parse(candidate);
        if (parsed && typeof parsed === "object") {
          return JSON.stringify(parsed, null, 2);
        }
      } catch (e) {
        const endChar = ch === "{" ? "}" : "]";
        const lastIdx = candidate.lastIndexOf(endChar);
        if (lastIdx > 0) {
          try {
            const parsed = JSON.parse(candidate.slice(0, lastIdx + 1));
            if (parsed && typeof parsed === "object") {
              return JSON.stringify(parsed, null, 2);
            }
          } catch (_) {}
        }
      }
    }
    return null;
  },

  toggleLineJsonPreview(btnEl, lineNo) {
    const lineDiv = (btnEl && btnEl.closest(".v-line")) || document.getElementById(`v-line-${lineNo}`);
    if (!lineDiv) return;
    const nextEl = lineDiv.nextElementSibling;
    if (nextEl && nextEl.classList.contains("v-json-preview-box") && nextEl.dataset.line === String(lineNo)) {
      nextEl.remove();
      return;
    }
    const textEl = lineDiv.querySelector(".v-line-text");
    const raw = textEl ? textEl.innerText : "";
    const formatted = this.extractFormattedJson(raw);
    if (!formatted) {
      if (this.toastInfo) this.toastInfo("当前行未检测到完整的 JSON 对象或数组");
      return;
    }
    const pre = document.createElement("pre");
    pre.className = "v-json-preview-box";
    pre.dataset.line = String(lineNo);
    pre.textContent = formatted;
    lineDiv.insertAdjacentElement("afterend", pre);
  },

  copyLineReference(lineNo) {
    const relPath = this.currentViewingFile ? this.currentViewingFile.relPath : "";
    const ref = relPath ? `${relPath}:${lineNo}` : `line:${lineNo}`;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(ref).then(() => {
        if (this.toastSuccess) this.toastSuccess(`✔ 已复制引用: ${ref}`);
      }).catch(() => {
        if (this.toastInfo) this.toastInfo(ref);
      });
    } else if (this.toastInfo) {
      this.toastInfo(ref);
    }
  },

  renderViewerFilteredLines(filterKw) {
    const viewer = document.getElementById("viewer-content");
    if (!viewer) return;

    const totalHits = this.viewerSearchTotalHits || (this.viewerFileAllHits ? this.viewerFileAllHits.length : 0);
    const loadedCount = this.viewerFileAllHits ? this.viewerFileAllHits.length : 0;
    const currentLvl = this.viewerLevelFilter || "ALL";

    if (totalHits === 0 && loadedCount === 0) {
      const desc = filterKw ? `包含 “<strong>${this.escape(filterKw)}</strong>”` : `级别为 <strong>${this.escape(currentLvl)}</strong>`;
      viewer.innerHTML = `
        <div style="text-align: center; color: var(--text-dim); padding: 50px 20px; font-size: 13px;">
          🔍 全文件未匹配到任何 ${desc} 的日志行
        </div>
      `;
      return;
    }

    let filterTip = "";
    if (filterKw && currentLvl !== "ALL") {
      filterTip = `级别为 ${this.escape(currentLvl)} 且包含 “${this.escape(filterKw)}”`;
    } else if (filterKw) {
      filterTip = `包含 “${this.escape(filterKw)}”`;
    } else if (currentLvl !== "ALL") {
      filterTip = `级别为 ${this.escape(currentLvl)}`;
    } else {
      filterTip = "全部";
    }

    viewer.innerHTML = `
      <div class="v-filter-header">
        <span style="color: var(--primary); font-weight: 600;">
          ✨ 过滤模式生效中（${filterTip}）：全文件共匹配到 <strong>${totalHits.toLocaleString()}</strong> 行日志
        </span>
        <span style="color: var(--text-dim); font-size: 11px;">
          点击行号可快速复制，点击右侧「🔍 上下文」可返回连续视图查看前后日志
        </span>
      </div>
      <div id="v-filter-top-spacer" style="height: 0px; width: 100%; flex-shrink: 0;"></div>
      <div id="v-filtered-lines-container" style="display: flex; flex-direction: column; width: 100%;"></div>
      <div id="v-filter-bottom-sentinel" class="v-sentinel" style="padding: 12px; text-align: center; color: var(--text-dim); font-size: 12px;"></div>
    `;

    const startIdx = 0;
    const endIdx = Math.min(this.viewerFilterStream?.batchSize || 200, loadedCount);
    const activeIdx = this.viewerFileSearchIndex >= 0 ? this.viewerFileSearchIndex : 0;
    this.renderFilteredWindow(startIdx, endIdx, activeIdx);
  },

  renderFilteredWindow(startIdx, endIdx, activeIdx = -1) {
    const container = document.getElementById("v-filtered-lines-container");
    const topSpacer = document.getElementById("v-filter-top-spacer");
    const sentinel = document.getElementById("v-filter-bottom-sentinel");
    const hits = this.viewerFileAllHits || [];
    if (!container || hits.length === 0) return;

    const rowH = this.viewerFilterStream?.rowHeight || 22;
    const topHeight = Math.max(0, startIdx * rowH);
    if (topSpacer) topSpacer.style.height = `${topHeight}px`;

    const { filterReg, searchReg } = this.getFilterAndSearchRegexes();
    const currentHitIdx = (this.viewerFilterSearchMatches && this.viewerFilterSearchMatchIdx >= 0)
      ? this.viewerFilterSearchMatches[this.viewerFilterSearchMatchIdx]
      : (activeIdx >= 0 ? activeIdx : this.viewerFileSearchIndex);

    container.innerHTML = "";
    const fragment = document.createDocumentFragment();
    for (let i = startIdx; i < endIdx; i++) {
      if (hits[i]) {
        fragment.appendChild(this.createFilteredLineElement(hits[i], i, filterReg, searchReg, i === currentHitIdx));
      }
    }
    container.appendChild(fragment);

    // 动态校准真实单行高度
    if (container.firstElementChild) {
      const sampleH = container.firstElementChild.offsetHeight;
      if (sampleH >= 14 && sampleH <= 48 && this.viewerFilterStream) {
        this.viewerFilterStream.rowHeight = sampleH;
      }
    }

    if (this.viewerFilterStream) {
      this.viewerFilterStream.renderedStartIdx = startIdx;
      this.viewerFilterStream.renderedEndIdx = endIdx;
      this.viewerFilterStream.topSpacerHeight = topHeight;
    }

    if (sentinel) {
      const totalHits = this.viewerSearchTotalHits || hits.length;
      if (endIdx < hits.length || hits.length < totalHits) {
        sentinel.innerHTML = `⬇ 下拉至尾部自动加载更多匹配日志 (已载入 ${endIdx - startIdx} 行，共 ${totalHits.toLocaleString()} 行)...`;
      } else {
        sentinel.innerHTML = `✔ 已到达尾部，全部 ${totalHits.toLocaleString()} 行匹配日志已就绪`;
      }
    }

    if (activeIdx >= 0 && activeIdx < hits.length && hits[activeIdx]) {
      this.viewerFileSearchIndex = activeIdx;
      const activeLineNo = hits[activeIdx].line_number;
      const activeEl = document.getElementById(`v-filter-line-${activeLineNo}`);
      if (activeEl) {
        document.querySelectorAll("#v-filtered-lines-container .v-line.v-line-highlight").forEach(el => el.classList.remove("v-line-highlight"));
        activeEl.classList.add("v-line-highlight");
        activeEl.scrollIntoView({ block: "center", behavior: "auto" });
      }
    }
  },

  async fetchSearchPage(page, pageSize = 5000) {
    if (!this.viewerSearchParams) return [];
    if (this.viewerSearchPageMap && this.viewerSearchPageMap.has(page)) {
      return this.viewerSearchPageMap.get(page);
    }
    const payload = {
      archive_id: this.viewerSearchParams.archiveID,
      file_path: this.viewerSearchParams.relPath,
      keyword: this.viewerSearchParams.keyword,
      level: this.viewerSearchParams.level,
      is_regex: this.viewerSearchParams.is_regex,
      case_sensitive: this.viewerSearchParams.case_sensitive,
      whole_word: this.viewerSearchParams.whole_word,
      page: page,
      page_size: pageSize,
      context_lines: this.viewerSearchParams.context_lines || 0
    };

    try {
      const res = await this.api("/api/search", "POST", payload);
      if (res.ok) {
        const data = await res.json();
        const hits = data.hits || [];
        if (!this.viewerSearchPageMap) this.viewerSearchPageMap = new Map();
        this.viewerSearchPageMap.set(page, hits);
        if (data.total_hits) {
          this.viewerSearchTotalHits = data.total_hits;
        }
        if (!this.viewerFileSearchHits || this.viewerFileSearchHits.length !== this.viewerSearchTotalHits) {
          this.viewerFileSearchHits = new Array(this.viewerSearchTotalHits);
        }
        const startIdx = (page - 1) * pageSize;
        for (let i = 0; i < hits.length; i++) {
          this.viewerFileSearchHits[startIdx + i] = hits[i];
        }
        this.viewerFileAllHits = this.viewerFileSearchHits;
        return hits;
      }
    } catch (e) {
      console.warn(`拉取搜索分页 ${page} 失败:`, e);
    }
    return [];
  },

  async ensureSearchHitAtIndex(globalIdx) {
    const total = this.viewerSearchTotalHits || 0;
    if (globalIdx < 0 || globalIdx >= total) return null;

    if (this.viewerFileSearchHits && this.viewerFileSearchHits[globalIdx]) {
      return this.viewerFileSearchHits[globalIdx];
    }

    const pageSize = this.viewerSearchPageSize || 5000;
    const page = Math.floor(globalIdx / pageSize) + 1;
    const offset = globalIdx % pageSize;

    const hits = await this.fetchSearchPage(page, pageSize);
    if (hits && hits.length > offset) {
      return hits[offset];
    }
    return null;
  },

  async ensureFilterHitsRange(startIdx, endIdx) {
    const total = this.viewerSearchTotalHits || 0;
    if (total <= 0) return;
    const safeStart = Math.max(0, Math.min(startIdx, total));
    const safeEnd = Math.max(safeStart, Math.min(endIdx, total));
    if (safeStart >= safeEnd) return;

    const pageSize = this.viewerSearchPageSize || 5000;
    const startPage = Math.floor(safeStart / pageSize) + 1;
    const endPage = Math.floor((safeEnd - 1) / pageSize) + 1;
    for (let p = startPage; p <= endPage; p++) {
      if (!this.viewerSearchPageMap || !this.viewerSearchPageMap.has(p)) {
        await this.fetchSearchPage(p, pageSize);
      }
    }
  },

  async jumpToFilteredIndex(targetIdx) {
    const total = this.viewerSearchTotalHits || (this.viewerFileAllHits ? this.viewerFileAllHits.length : 0);
    if (total === 0 || targetIdx < 0 || targetIdx >= total) return;

    this.viewerFileSearchIndex = targetIdx;
    const stream = this.viewerFilterStream;

    // 1. 如果目标行已在已渲染窗口内且有实体，直接居中定位并高亮
    if (stream && targetIdx >= stream.renderedStartIdx && targetIdx < stream.renderedEndIdx && this.viewerFileAllHits && this.viewerFileAllHits[targetIdx]) {
      const activeLineNo = this.viewerFileAllHits[targetIdx].line_number;
      const targetEl = document.getElementById(`v-filter-line-${activeLineNo}`);
      if (targetEl) {
        document.querySelectorAll("#v-filtered-lines-container .v-line.v-line-highlight").forEach(el => el.classList.remove("v-line-highlight"));
        targetEl.classList.add("v-line-highlight");

        document.querySelectorAll("#v-filtered-lines-container mark.v-match.v-match-active").forEach(m => m.classList.remove("v-match-active"));
        const markEl = targetEl.querySelector("mark.v-match");
        if (markEl) markEl.classList.add("v-match-active");

        targetEl.scrollIntoView({ block: "center", behavior: "auto" });
        return;
      }
    }

    // 2. 目标行在视口之外：确保目标批次已载入并渲染新切片
    const batchSize = stream?.batchSize || 200;
    const startIdx = Math.max(0, Math.min(targetIdx - 50, total - batchSize));
    const endIdx = Math.min(total, startIdx + batchSize);

    await this.ensureFilterHitsRange(startIdx, endIdx);
    this.renderFilteredWindow(startIdx, endIdx, targetIdx);
  },

  async loadNextBatchFilteredLines() {
    const stream = this.viewerFilterStream;
    const total = this.viewerSearchTotalHits || (this.viewerFileAllHits ? this.viewerFileAllHits.length : 0);
    if (!stream || total === 0 || stream.isLoadingNext || stream.renderedEndIdx >= total) return;
    stream.isLoadingNext = true;

    const sentinel = document.getElementById("v-filter-bottom-sentinel");
    if (sentinel) {
      sentinel.innerHTML = `<span class="spinner-border spinner-border-sm" style="margin-right: 6px;"></span>正在加载更多匹配日志...`;
    }

    const fromIdx = stream.renderedEndIdx;
    const toIdx = Math.min(fromIdx + stream.batchSize, total);

    await this.ensureFilterHitsRange(fromIdx, toIdx);

    const hits = this.viewerFileAllHits || [];
    const { filterReg, searchReg } = this.getFilterAndSearchRegexes();
    const currentHitIdx = (this.viewerFilterSearchMatches && this.viewerFilterSearchMatchIdx >= 0)
      ? this.viewerFilterSearchMatches[this.viewerFilterSearchMatchIdx]
      : this.viewerFileSearchIndex;

    const container = document.getElementById("v-filtered-lines-container");
    if (container) {
      const fragment = document.createDocumentFragment();
      for (let i = fromIdx; i < toIdx; i++) {
        if (hits[i]) {
          fragment.appendChild(this.createFilteredLineElement(hits[i], i, filterReg, searchReg, i === currentHitIdx));
        }
      }
      container.appendChild(fragment);

      stream.renderedEndIdx = toIdx;

      // 剪除顶部多余节点以防 DOM 过大 (软上限 600 行)
      if (container.children.length > stream.maxDomLines) {
        const pruneCount = stream.batchSize;
        const rowH = stream.rowHeight || 22;
        for (let i = 0; i < pruneCount && container.firstChild; i++) {
          container.removeChild(container.firstChild);
        }
        stream.renderedStartIdx += pruneCount;
        stream.topSpacerHeight += pruneCount * rowH;
        const topSpacer = document.getElementById("v-filter-top-spacer");
        if (topSpacer) topSpacer.style.height = `${stream.topSpacerHeight}px`;
      }
    }

    if (sentinel) {
      if (toIdx < total) {
        sentinel.innerHTML = `⬇ 下拉至尾部自动加载更多匹配日志 (已载入 ${toIdx} 行，共 ${total.toLocaleString()} 行)...`;
      } else {
        sentinel.innerHTML = `✔ 已到达尾部，全部 ${total.toLocaleString()} 行匹配日志已就绪`;
      }
    }

    stream.isLoadingNext = false;
  },

  async loadPrevBatchFilteredLines() {
    const stream = this.viewerFilterStream;
    if (!stream || stream.isLoadingPrev || stream.renderedStartIdx <= 0) return;
    stream.isLoadingPrev = true;

    const prevStartIdx = Math.max(0, stream.renderedStartIdx - stream.batchSize);
    const prevEndIdx = stream.renderedStartIdx;
    const count = prevEndIdx - prevStartIdx;
    if (count <= 0) {
      stream.isLoadingPrev = false;
      return;
    }

    await this.ensureFilterHitsRange(prevStartIdx, prevEndIdx);

    const hits = this.viewerFileAllHits || [];
    const { filterReg, searchReg } = this.getFilterAndSearchRegexes();
    const currentHitIdx = (this.viewerFilterSearchMatches && this.viewerFilterSearchMatchIdx >= 0)
      ? this.viewerFilterSearchMatches[this.viewerFilterSearchMatchIdx]
      : this.viewerFileSearchIndex;

    const container = document.getElementById("v-filtered-lines-container");
    const viewer = document.getElementById("viewer-content");
    if (container && viewer) {
      const fragment = document.createDocumentFragment();
      for (let i = prevStartIdx; i < prevEndIdx; i++) {
        if (hits[i]) {
          fragment.appendChild(this.createFilteredLineElement(hits[i], i, filterReg, searchReg, i === currentHitIdx));
        }
      }

      const oldScrollHeight = viewer.scrollHeight;
      const oldScrollTop = viewer.scrollTop;

      container.insertBefore(fragment, container.firstChild);

      const rowH = stream.rowHeight || 22;
      const restoredHeight = count * rowH;
      stream.renderedStartIdx = prevStartIdx;
      stream.topSpacerHeight = Math.max(0, stream.topSpacerHeight - restoredHeight);

      const topSpacer = document.getElementById("v-filter-top-spacer");
      if (topSpacer) topSpacer.style.height = `${stream.topSpacerHeight}px`;

      const addedHeight = viewer.scrollHeight - oldScrollHeight;
      viewer.scrollTop = oldScrollTop + addedHeight;
    }

    stream.isLoadingPrev = false;
  },

  selectFilteredLine(idx) {
    const hits = this.viewerFileAllHits || this.viewerFileSearchHits;
    if (!hits || idx < 0 || idx >= hits.length || !hits[idx]) return;
    this.viewerFileSearchIndex = idx;

    document.querySelectorAll("#viewer-content .v-line.v-line-highlight").forEach(el => el.classList.remove("v-line-highlight"));
    const lineNo = hits[idx].line_number;
    const targetEl = document.getElementById(`v-filter-line-${lineNo}`);
    if (targetEl) {
      targetEl.classList.add("v-line-highlight");
    }
  },

  exitFilterAndJumpToLine(lineNo) {
    const filterCheckbox = document.getElementById("viewer-search-filter-mode");
    if (filterCheckbox) filterCheckbox.checked = false;
    const filterWrap = document.getElementById("viewer-filter-input-wrap");
    if (filterWrap) filterWrap.style.display = "none";
    const filterBadge = document.getElementById("viewer-filter-badge");
    if (filterBadge) filterBadge.style.display = "none";

    this.viewerIsFilterMode = false;
    this.viewerLevelFilter = "ALL";
    this.viewerFilterSearchMatches = [];
    this.viewerFilterSearchMatchIdx = -1;

    document.querySelectorAll(".v-level-pill").forEach(p => {
      p.classList.toggle("active", p.id === "pill-level-all");
    });

    const input = document.getElementById("viewer-search-kw");
    if (input) {
      input.placeholder = "全文件搜索 (Enter 下一个, Shift+Enter 上一个)...";
    }
    const keyword = (input ? input.value : "").trim();

    if (this.currentViewingFile) {
      this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size, lineNo, keyword);
    }
  },

  async viewerSearchNext() {
    if (this.viewerIsFilterMode) {
      const searchInput = document.getElementById("viewer-search-kw");
      const searchKw = (searchInput ? searchInput.value : "").trim();
      if (searchKw) {
        if (!this.viewerFilterSearchMatches || this.viewerFilterSearchMatches.length === 0) {
          const counter = document.getElementById("viewer-search-counter");
          if (counter) counter.innerText = "0 / 0 (无匹配)";
          return;
        }
        this.viewerFilterSearchMatchIdx = (this.viewerFilterSearchMatchIdx + 1) % this.viewerFilterSearchMatches.length;
        const targetHitIdx = this.viewerFilterSearchMatches[this.viewerFilterSearchMatchIdx];
        const counter = document.getElementById("viewer-search-counter");
        if (counter) {
          counter.innerText = `${this.viewerFilterSearchMatchIdx + 1} / ${this.viewerFilterSearchMatches.length.toLocaleString()}`;
        }
        await this.jumpToFilteredIndex(targetHitIdx);
        return;
      }

      const total = this.viewerSearchTotalHits || (this.viewerFileAllHits ? this.viewerFileAllHits.length : 0);
      if (total === 0) return;
      const nextIdx = (this.viewerFileSearchIndex + 1) % total;
      await this.jumpToFilteredIndex(nextIdx);
      return;
    }

    const total = this.viewerSearchTotalHits || (this.viewerFileSearchHits ? this.viewerFileSearchHits.length : 0);
    if (total === 0) return;

    const nextIdx = (this.viewerFileSearchIndex + 1) % total;
    await this.navigateToSearchHitIndex(nextIdx);
  },

  async viewerSearchPrev() {
    if (this.viewerIsFilterMode) {
      const searchInput = document.getElementById("viewer-search-kw");
      const searchKw = (searchInput ? searchInput.value : "").trim();
      if (searchKw) {
        if (!this.viewerFilterSearchMatches || this.viewerFilterSearchMatches.length === 0) {
          const counter = document.getElementById("viewer-search-counter");
          if (counter) counter.innerText = "0 / 0 (无匹配)";
          return;
        }
        this.viewerFilterSearchMatchIdx = (this.viewerFilterSearchMatchIdx - 1 + this.viewerFilterSearchMatches.length) % this.viewerFilterSearchMatches.length;
        const targetHitIdx = this.viewerFilterSearchMatches[this.viewerFilterSearchMatchIdx];
        const counter = document.getElementById("viewer-search-counter");
        if (counter) {
          counter.innerText = `${this.viewerFilterSearchMatchIdx + 1} / ${this.viewerFilterSearchMatches.length.toLocaleString()}`;
        }
        await this.jumpToFilteredIndex(targetHitIdx);
        return;
      }

      const total = this.viewerSearchTotalHits || (this.viewerFileAllHits ? this.viewerFileAllHits.length : 0);
      if (total === 0) return;

      // 如果在第 0 条，循环跳至全文件最后一条 (total - 1)
      const nextIdx = (this.viewerFileSearchIndex - 1 + total) % total;
      await this.jumpToFilteredIndex(nextIdx);
      return;
    }

    const total = this.viewerSearchTotalHits || (this.viewerFileSearchHits ? this.viewerFileSearchHits.length : 0);
    if (total === 0) return;

    // 如果在第 0 条，循环跳至全文件最后一条 (total - 1)
    const nextIdx = (this.viewerFileSearchIndex - 1 + total) % total;
    await this.navigateToSearchHitIndex(nextIdx);
  },

  async navigateToSearchHitIndex(targetIdx) {
    const total = this.viewerSearchTotalHits || (this.viewerFileSearchHits ? this.viewerFileSearchHits.length : 0);
    if (total === 0 || targetIdx < 0 || targetIdx >= total) return;

    this.viewerFileSearchIndex = targetIdx;
    const counter = document.getElementById("viewer-search-counter");
    if (counter) {
      counter.innerText = `${targetIdx + 1} / ${total.toLocaleString()}`;
    }

    const hit = await this.ensureSearchHitAtIndex(targetIdx);
    if (hit) {
      const input = document.getElementById("viewer-search-kw");
      const keyword = (input ? input.value : "").trim();
      this.jumpToMatchLine(hit.line_number, keyword);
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

    const reg = this.buildSearchHighlightRegex(keyword, isCase, isRegex, isWholeWord);
    if (!reg) return;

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

  scrollViewerToTop() {
    const viewer = document.getElementById("viewer-content");
    if (!viewer) return;
    if (this.viewerIsFilterMode) {
      const total = this.viewerSearchTotalHits || (this.viewerFileAllHits ? this.viewerFileAllHits.length : 0);
      if (total > 0 && typeof this.jumpToFilteredIndex === "function") {
        this.jumpToFilteredIndex(0);
        return;
      }
      viewer.scrollTo({ top: 0, behavior: "smooth" });
      return;
    }
    if (this.viewerStream && this.viewerStream.baseStartLine > 1 && this.currentViewingFile) {
      const curLine = this.getCurrentViewerVisibleLine();
      this.recordViewerJumpReturn(curLine);
      this.loadFileContent(
        this.currentViewingFile.archiveID,
        this.currentViewingFile.relPath,
        this.currentViewingFile.size || 0,
        0,
        "",
        1,
        this.viewerStream.batchSize || 500
      );
      return;
    }
    if ((viewer.scrollTop || 0) > 300) {
      this.recordViewerJumpReturn(this.getCurrentViewerVisibleLine());
    }
    viewer.scrollTo({ top: 0, behavior: "smooth" });
  },

  getCurrentViewerVisibleLine() {
    if (!this.viewerStream || !this.viewerStream.loadedLines || this.viewerStream.loadedLines.length === 0) {
      return 0;
    }
    const viewer = document.getElementById("viewer-content");
    const base = this.viewerStream.baseStartLine || 1;
    const renderedIdx = this.viewerStream.renderedStartIdx || 0;
    const topSpacer = this.viewerStream.topSpacerHeight || 0;
    const rowH = this.viewerStream.rowHeight || 22;
    const scrollTop = (viewer && typeof viewer.scrollTop === "number") ? viewer.scrollTop : 0;
    const offsetLines = Math.floor(Math.max(0, scrollTop - topSpacer) / rowH);
    const maxLine = base + this.viewerStream.loadedLines.length - 1;
    return Math.min(maxLine, Math.max(base, base + renderedIdx + offsetLines));
  },

  recordViewerJumpReturn(lineNo) {
    if (!lineNo || lineNo < 1) return;
    this.viewerJumpReturnLine = lineNo;
    const returnBtn = document.getElementById("btn-viewer-nav-return");
    if (returnBtn) {
      returnBtn.style.display = "inline-flex";
      returnBtn.innerText = `↩ 第 ${lineNo} 行`;
      returnBtn.title = `返回跳转前位置 (第 ${lineNo} 行)`;
    }
  },

  returnToPreviousViewerLine() {
    const lineNo = this.viewerJumpReturnLine || 0;
    this.viewerJumpReturnLine = 0;
    const returnBtn = document.getElementById("btn-viewer-nav-return");
    if (returnBtn) returnBtn.style.display = "none";
    if (!lineNo || lineNo < 1) return;

    const targetEl = document.getElementById(`v-line-${lineNo}`);
    if (targetEl) {
      document.querySelectorAll(".v-line.v-line-highlight").forEach(el => el.classList.remove("v-line-highlight"));
      targetEl.classList.add("v-line-highlight");
      targetEl.scrollIntoView({ block: "center", behavior: "smooth" });
    } else if (this.currentViewingFile) {
      this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size || 0, lineNo, "");
    }
  },

  scrollViewerToBottom() {
    const viewer = document.getElementById("viewer-content");
    if (!viewer) return;
    if (this.viewerIsFilterMode) {
      const total = this.viewerSearchTotalHits || (this.viewerFileAllHits ? this.viewerFileAllHits.length : 0);
      if (total > 0 && typeof this.jumpToFilteredIndex === "function") {
        this.jumpToFilteredIndex(total - 1);
        return;
      }
      viewer.scrollTo({ top: viewer.scrollHeight, behavior: "smooth" });
      return;
    }
    if (this._viewerJumpingTail) return;
    if (this.viewerStream && this.viewerStream.hasMore && this.currentViewingFile) {
      const curLine = this.getCurrentViewerVisibleLine();
      this.recordViewerJumpReturn(curLine);
      const batchSize = this.viewerStream.batchSize || 500;
      const tailBtn = document.getElementById("btn-viewer-nav-bottom");
      this._viewerJumpingTail = true;
      if (tailBtn) {
        tailBtn.disabled = true;
        tailBtn.innerText = "⏳ 加载尾部...";
      }
      const restoreBtn = () => {
        this._viewerJumpingTail = false;
        if (tailBtn) {
          tailBtn.disabled = false;
          tailBtn.innerText = "↓ 尾部";
        }
      };
      Promise.resolve(
        this.loadFileContent(
          this.currentViewingFile.archiveID,
          this.currentViewingFile.relPath,
          this.currentViewingFile.size || 0,
          0,
          "",
          -batchSize,
          batchSize
        )
      ).finally(restoreBtn);
      return;
    }
    const clientH = viewer.clientHeight || 0;
    const curTop = viewer.scrollTop || 0;
    if (viewer.scrollHeight - (curTop + clientH) > 300) {
      this.recordViewerJumpReturn(this.getCurrentViewerVisibleLine());
    }
    viewer.scrollTo({ top: viewer.scrollHeight, behavior: "smooth" });
  },

  jumpToNextErrorLine(direction = 1) {
    if (!this.viewerStream || !this.viewerStream.loadedLines || this.viewerStream.loadedLines.length === 0) {
      if (this.toastInfo) this.toastInfo("请先打开日志文件");
      return;
    }
    const { baseStartLine, loadedLines } = this.viewerStream;
    const errorLines = [];
    for (let i = 0; i < loadedLines.length; i++) {
      if (this.detectLineLevel(loadedLines[i]) === "v-level-error") {
        errorLines.push(baseStartLine + i);
      }
    }
    if (errorLines.length === 0) {
      if (this.toastInfo) this.toastInfo("当前已加载日志窗口内未发现 ERROR 行");
      return;
    }
    const currentHL = document.querySelector("#v-lines-container .v-line.v-line-highlight");
    const curLine = currentHL ? parseInt(currentHL.dataset.line, 10) : (this.viewerLastErrorJumpLine || (direction > 0 ? 0 : Number.MAX_SAFE_INTEGER));
    let target = errorLines[0];
    if (direction > 0) {
      const next = errorLines.find(ln => ln > curLine);
      target = next !== undefined ? next : errorLines[0];
    } else {
      const prevList = errorLines.filter(ln => ln < curLine);
      target = prevList.length > 0 ? prevList[prevList.length - 1] : errorLines[errorLines.length - 1];
    }
    this.viewerLastErrorJumpLine = target;
    const targetEl = document.getElementById(`v-line-${target}`);
    document.querySelectorAll(".v-line.v-line-highlight").forEach(el => el.classList.remove("v-line-highlight"));
    if (targetEl) {
      targetEl.classList.add("v-line-highlight");
      targetEl.scrollIntoView({ block: "center", behavior: "smooth" });
    } else if (this.currentViewingFile) {
      this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size || 0, target, "");
    }
  },

  async jumpToTimestamp() {
    const input = document.getElementById("viewer-jump-time");
    const raw = (input ? input.value : "").trim();
    if (!raw || !this.currentViewingFile) return;

    const timeMatch = raw.match(/(\d{1,2}:\d{2}(?::\d{2})?)/);
    const targetTime = timeMatch ? timeMatch[1] : raw;

    if (this.viewerStream && this.viewerStream.loadedLines && this.viewerStream.loadedLines.length > 0) {
      const { baseStartLine, loadedLines } = this.viewerStream;
      let foundLine = 0;
      for (let i = 0; i < loadedLines.length; i++) {
        if (loadedLines[i].includes(targetTime)) {
          foundLine = baseStartLine + i;
          break;
        }
      }
      if (foundLine > 0) {
        const el = document.getElementById(`v-line-${foundLine}`);
        document.querySelectorAll(".v-line.v-line-highlight").forEach(n => n.classList.remove("v-line-highlight"));
        if (el) {
          el.classList.add("v-line-highlight");
          el.scrollIntoView({ block: "center", behavior: "smooth" });
          return;
        }
      }
    }

    try {
      const res = await this.api("/api/search", "POST", {
        archive_id: this.currentViewingFile.archiveID,
        keyword: targetTime,
        file_path: this.currentViewingFile.relPath,
        level: "ALL",
        limit: 1
      });
      if (res && res.hits && res.hits.length > 0) {
        const hitLine = res.hits[0].line_number;
        this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size || 0, hitLine, targetTime);
      } else if (this.toastInfo) {
        this.toastInfo(`未在当前文件中找到时间点 "${targetTime}"`);
      }
    } catch (e) {
      if (this.toastError) this.toastError(`时间点跳转失败: ${e.message}`);
    }
  },

  // 跨页面或从搜索结果中打开日志查看器并直达指定行
  async openViewerAndJump(archiveID, relPath, lineNo = 0, keyword = "", targetSubMatch = "") {
    if (!archiveID || !relPath) return;
    const browserModal = document.getElementById("modal-file-browser");
    if (browserModal && browserModal.classList.contains("active") && this.currentViewingArchiveID === archiveID && this.browserFiles && this.browserFiles.length > 0) {
      let fileToOpen = this.browserFiles.find(f => !f.is_directory && f.relative_path === relPath);
      if (!fileToOpen) {
        fileToOpen = this.browserFiles.find(f => !f.is_directory && (f.relative_path.endsWith(relPath) || relPath.endsWith(f.relative_path)));
      }
      const actualPath = fileToOpen ? fileToOpen.relative_path : relPath;
      const actualSize = fileToOpen ? fileToOpen.size : 0;
      this.ensureParentDirsExpanded(actualPath);
      this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
      this.loadFileContent(archiveID, actualPath, actualSize, lineNo, keyword, 1, 500, targetSubMatch);
      this.openModal("modal-file-browser");
    } else {
      await this.viewFiles(archiveID, relPath, lineNo, keyword, targetSubMatch);
    }
  },

  // 下载指定归档包内的具体日志文件
  downloadFile(archiveID, relPath) {
    if (!archiveID || !relPath) return;
    const params = new URLSearchParams({ path: relPath });
    if (this.token) {
      params.set("token", this.token);
    }
    if (this.shareToken) {
      params.set("share", this.shareToken);
    }
    const url = `/api/archives/${archiveID}/download-file?${params.toString()}`;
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
    const params = new URLSearchParams();
    if (this.token) {
      params.set("token", this.token);
    }
    if (this.shareToken) {
      params.set("share", this.shareToken);
    }
    const qs = params.toString();
    const url = `/api/archives/${archiveID}/download${qs ? `?${qs}` : ""}`;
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

    // 点击页面其他区域自动收起标签下拉列表与视图设置菜单
    document.addEventListener("click", (e) => {
      const dropdown = document.getElementById("tab-list-dropdown");
      const toggleBtn = document.getElementById("btn-tab-dropdown-toggle");
      if (dropdown && dropdown.style.display !== "none") {
        if (!dropdown.contains(e.target) && (!toggleBtn || !toggleBtn.contains(e.target))) {
          this.closeTabListDropdown();
        }
      }
      const settingsMenu = document.getElementById("viewer-view-settings-menu");
      const settingsBtn = document.getElementById("btn-viewer-view-settings");
      if (settingsMenu && settingsMenu.style.display !== "none") {
        if (!settingsMenu.contains(e.target) && (!settingsBtn || !settingsBtn.contains(e.target))) {
          settingsMenu.style.display = "none";
        }
      }
    });

    this.initSidebarResizer();
  },

  toggleViewerViewSettings(event) {
    if (event) event.stopPropagation();
    const menu = document.getElementById("viewer-view-settings-menu");
    if (!menu) return;
    menu.style.display = menu.style.display === "none" ? "flex" : "none";
  },

  closeViewerViewSettings() {
    const menu = document.getElementById("viewer-view-settings-menu");
    if (menu) menu.style.display = "none";
  },

  initSidebarResizer() {
    const sidebar = document.getElementById("file-browser-sidebar");
    const resizer = document.getElementById("file-browser-resizer");
    if (!sidebar || !resizer) return;

    const savedWidth = parseInt(localStorage.getItem("viewerSidebarWidth") || "0", 10);
    if (savedWidth >= 200 && savedWidth <= 520) {
      sidebar.style.width = `${savedWidth}px`;
    }

    if (resizer.dataset.bound === "1") return;
    resizer.dataset.bound = "1";

    let dragging = false;
    let startX = 0;
    let startWidth = 280;

    resizer.addEventListener("mousedown", (e) => {
      if (sidebar.classList.contains("collapsed")) return;
      dragging = true;
      startX = e.clientX;
      startWidth = sidebar.getBoundingClientRect().width || 280;
      resizer.classList.add("dragging");
      document.body.style.cursor = "col-resize";
      document.body.style.userSelect = "none";
      e.preventDefault();
    });

    document.addEventListener("mousemove", (e) => {
      if (!dragging) return;
      let nextW = Math.round(startWidth + (e.clientX - startX));
      if (nextW < 200) nextW = 200;
      if (nextW > 520) nextW = 520;
      sidebar.style.width = `${nextW}px`;
    });

    document.addEventListener("mouseup", () => {
      if (!dragging) return;
      dragging = false;
      resizer.classList.remove("dragging");
      document.body.style.cursor = "";
      document.body.style.userSelect = "";
      const finalW = Math.round(sidebar.getBoundingClientRect().width);
      if (finalW >= 200 && finalW <= 520) {
        localStorage.setItem("viewerSidebarWidth", String(finalW));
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
      container.innerHTML = '<div class="tab-list-empty" style="padding: 20px 14px; text-align: center; color: var(--text-dim); font-size: 12px;">暂无打开的文件标签<br><span style="font-size: 11px; opacity: 0.75; margin-top: 4px; display: inline-block;">🔍 全包检索与分析标签始终常驻</span></div>';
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
    if (!this.openedTabs || this.openedTabs.length === 0) return;
    if (this.isArchiveSearchTabActive || !this.currentViewingFile) {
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

    if (!this.openedTabs) {
      this.openedTabs = [];
    }

    // 核心优化：全包检索与分析作为常驻标签，标签栏始终保持展示
    tabsBar.style.display = "flex";
    if (tabsActions) {
      tabsActions.style.display = "flex";
    }

    const tabLen = this.openedTabs.length;
    if (countBadge) countBadge.innerText = tabLen;
    if (totalCount) totalCount.innerText = tabLen;

    // 自适应“✕ 全部”快捷按钮状态
    const btnCloseAll = document.querySelector(".btn-tab-close-all");
    if (btnCloseAll) {
      btnCloseAll.disabled = tabLen === 0;
      btnCloseAll.style.opacity = tabLen === 0 ? "0.35" : "1";
      btnCloseAll.style.cursor = tabLen === 0 ? "default" : "pointer";
    }

    const currentFile = this.currentViewingFile;
    const isSearchActive = this.isArchiveSearchTabActive === true;

    // 前置注入固定常驻的「🔍 全包检索」专属标签项 (永远不可被关闭)
    let html = `
      <div class="viewer-tab-item viewer-tab-search-item${isSearchActive ? ' active' : ''}" onclick="app.switchToArchiveSearchTab()" title="打开全包关键词与时序事件智能检索引擎 (常驻)">
        <span class="viewer-tab-icon">🔍</span>
        <span class="viewer-tab-title">全包检索与分析</span>
      </div>
    `;

    this.openedTabs.forEach((tab, idx) => {
      const isActive = !isSearchActive && currentFile && currentFile.archiveID === tab.archiveID && currentFile.relPath === tab.relPath;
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

  // 切换至内嵌「🔍 全包检索与分析」标签页
  switchToArchiveSearchTab() {
    this.isArchiveSearchTabActive = true;
    this._viewerLoadEpoch = (this._viewerLoadEpoch || 0) + 1;
    if (this._viewerLoadAbortCtrl) {
      try {
        this._viewerLoadAbortCtrl.abort();
      } catch (_) {}
      this._viewerLoadAbortCtrl = null;
    }
    const txtViewer = document.getElementById("viewer-content");
    const csvWrapper = document.getElementById("csv-viewer-wrapper");
    const txtSearch = document.getElementById("viewer-search-bar");
    const searchView = document.getElementById("viewer-search-view");
    const pathEl = document.getElementById("viewer-filepath");
    const metaEl = document.getElementById("viewer-meta");
    const btnToggleCsv = document.getElementById("btn-toggle-csv-view");
    const btnChart = document.getElementById("btn-view-file-chart");
    const dlBtn = document.getElementById("btn-download-current-file");
    const statusBadge = document.getElementById("viewer-scroll-status");
    const shareFileBtn = document.getElementById("btn-share-current-file");
    const singleFileAiBtn = document.getElementById("btn-single-file-ai");

    const headerEl = document.getElementById("file-viewer-header");
    if (headerEl) headerEl.style.display = "none";
    const panesContainer = document.getElementById("viewer-panes-container");
    if (panesContainer) panesContainer.style.display = "none";
    if (txtViewer) txtViewer.style.display = "none";
    if (csvWrapper) csvWrapper.style.display = "none";
    if (txtSearch) txtSearch.style.display = "none";
    const floatNav = document.getElementById("viewer-floating-nav");
    if (floatNav) floatNav.style.display = "none";
    const splitBtn = document.getElementById("btn-viewer-split");
    if (splitBtn) splitBtn.style.display = "none";
    if (this.viewerSplitActive && this.toggleViewerSplitMode) this.toggleViewerSplitMode(false);
    const filterBanner = document.getElementById("viewer-filter-status-banner");
    if (filterBanner) filterBanner.style.display = "none";
    if (btnToggleCsv) btnToggleCsv.style.display = "none";
    if (btnChart) btnChart.style.display = "none";
    if (dlBtn) dlBtn.style.display = "none";
    if (statusBadge) statusBadge.style.display = "none";
    if (shareFileBtn) shareFileBtn.style.display = "none";
    if (singleFileAiBtn) singleFileAiBtn.style.display = "none";

    // 取消左侧文件树选中高亮，符合全包检索心智
    const treeContainer = document.getElementById("file-tree-container");
    if (treeContainer && typeof treeContainer.querySelectorAll === "function") {
      treeContainer.querySelectorAll(".file-tree-file.active").forEach(el => el.classList.remove("active"));
    }

    if (pathEl) pathEl.innerText = "🔍 全包关键词与时序事件智能检索";
    if (metaEl) metaEl.innerText = "跨文件毫秒级检索，包含时序直方图与 TraceID 链路下钻";

    if (searchView) {
      searchView.style.display = "block";
      setTimeout(() => {
        const kw = document.getElementById("search-keyword");
        if (kw) {
          kw.focus();
          kw.select();
        }
      }, 50);
    }

    this.renderViewerTabs();
  },

  // 快速切换至指定文件标签
  switchToTab(index) {
    this.isArchiveSearchTabActive = false;
    if (!this.openedTabs || index < 0 || index >= this.openedTabs.length) return;
    const tab = this.openedTabs[index];
    if (this.currentViewingFile && this.currentViewingFile.archiveID === tab.archiveID && this.currentViewingFile.relPath === tab.relPath) {
      const headerEl = document.getElementById("file-viewer-header");
      if (headerEl) headerEl.style.display = "flex";
      const searchView = document.getElementById("viewer-search-view");
      if (searchView) searchView.style.display = "none";
      const panesContainer = document.getElementById("viewer-panes-container");
      if (panesContainer) panesContainer.style.display = "flex";
      const txtViewer = document.getElementById("viewer-content");
      if (txtViewer) txtViewer.style.display = "flex";
      const txtSearch = document.getElementById("viewer-search-bar");
      if (txtSearch) txtSearch.style.display = "flex";
      this.renderViewerTabs();
      return;
    }
    this.loadFileContent(tab.archiveID, tab.relPath, tab.size || 0);
  },

  // 关闭单个标签
  closeTab(index, event) {
    if (event) event.stopPropagation();
    if (!this.openedTabs || index < 0 || index >= this.openedTabs.length) return;

    const closedTab = this.openedTabs[index];
    const isClosingActive = !this.isArchiveSearchTabActive && this.currentViewingFile && this.currentViewingFile.archiveID === closedTab.archiveID && this.currentViewingFile.relPath === closedTab.relPath;

    // 从列表中剔除
    this.openedTabs.splice(index, 1);

    if (isClosingActive) {
      if (this.openedTabs.length > 0) {
        // 自动激活相邻标签（优先当前位置或前一个）
        const nextIndex = Math.min(index, this.openedTabs.length - 1);
        const nextTab = this.openedTabs[nextIndex];
        this.loadFileContent(nextTab.archiveID, nextTab.relPath, nextTab.size || 0);
      } else {
        // 核心优化：关闭最后一个打开的文件时，自动平滑回退激活常驻的「🔍 全包检索与分析」标签页
        this.currentViewingFile = null;
        this.switchToArchiveSearchTab();
        return;
      }
    } else if (this.openedTabs.length === 0 && !this.isArchiveSearchTabActive) {
      // 若当前未激活任何文件且标签列表已空，自动回退到全包检索
      this.currentViewingFile = null;
      this.switchToArchiveSearchTab();
      return;
    }

    this.renderViewerTabs();
  },

  // 关闭全部标签
  closeAllTabs() {
    this.openedTabs = [];
    this.closeTabListDropdown();
    // 核心优化：关闭全部文件标签后，自动聚焦至常驻的「🔍 全包检索与分析」标签页
    this.currentViewingFile = null;
    this.switchToArchiveSearchTab();
  },

  // 清空主查看器内容（所有标签关闭时调用）
  clearViewerContent() {
    this.currentViewingFile = null;
    this._viewerLoadEpoch = (this._viewerLoadEpoch || 0) + 1;
    if (this._viewerLoadAbortCtrl) {
      try {
        this._viewerLoadAbortCtrl.abort();
      } catch (_) {}
      this._viewerLoadAbortCtrl = null;
    }
    this.viewerMatches = [];
    this.viewerMatchIndex = -1;

    const pathEl = document.getElementById("viewer-filepath");
    if (pathEl) pathEl.innerText = "请从左侧选择文件查看";
    const metaEl = document.getElementById("viewer-meta");
    if (metaEl) metaEl.innerText = "";

    const panesContainer = document.getElementById("viewer-panes-container");
    if (panesContainer) panesContainer.style.display = "flex";
    const txtViewer = document.getElementById("viewer-content");
    if (txtViewer) {
      txtViewer.innerHTML = `<div style="text-align: center; color: var(--text-dim); padding: 80px 20px; font-size: 13px;">请从左侧文件树选择文件或点击已打开的标签</div>`;
      txtViewer.style.display = "flex";
    }

    const csvWrapper = document.getElementById("csv-viewer-wrapper");
    if (csvWrapper) csvWrapper.style.display = "none";
    const txtSearch = document.getElementById("viewer-search-bar");
    if (txtSearch) txtSearch.style.display = "none";
    const floatNav = document.getElementById("viewer-floating-nav");
    if (floatNav) floatNav.style.display = "none";
    const splitBtn = document.getElementById("btn-viewer-split");
    if (splitBtn) splitBtn.style.display = "none";
    if (this.viewerSplitActive && this.toggleViewerSplitMode) this.toggleViewerSplitMode(false);
    const filterBanner = document.getElementById("viewer-filter-status-banner");
    if (filterBanner) filterBanner.style.display = "none";

    const btnToggleCsv = document.getElementById("btn-toggle-csv-view");
    if (btnToggleCsv) btnToggleCsv.style.display = "none";
    const btnChart = document.getElementById("btn-view-file-chart");
    if (btnChart) btnChart.style.display = "none";
    const dlBtn = document.getElementById("btn-download-current-file");
    if (dlBtn) dlBtn.style.display = "none";
    const statusBadge = document.getElementById("viewer-scroll-status");
    if (statusBadge) statusBadge.style.display = "none";

    // 取消左侧目录树激活高亮
    const treeContainer = document.getElementById("file-tree-container");
    if (treeContainer && typeof treeContainer.querySelectorAll === "function") {
      treeContainer.querySelectorAll(".file-tree-file.active").forEach(el => el.classList.remove("active"));
    }
  },

  // 切换日志查看器左侧文件目录树的收起与展开
  toggleFileTreeCollapse() {
    const sidebar = document.querySelector(".file-browser-sidebar");
    const expandBtn = document.getElementById("btn-expand-tree-bar");
    const expandSearchBtn = document.getElementById("btn-expand-tree-search");
    if (!sidebar) return;
    const isCollapsed = sidebar.classList.toggle("collapsed");
    if (expandBtn) {
      expandBtn.style.display = isCollapsed ? "inline-flex" : "none";
    }
    if (expandSearchBtn) {
      expandSearchBtn.style.display = isCollapsed ? "inline-flex" : "none";
    }
    setTimeout(() => {
      window.dispatchEvent(new Event("resize"));
    }, 220);
  },

  toggleViewerSplitMode(forceState) {
    const splitPane = document.getElementById("viewer-split-pane");
    const splitBtn = document.getElementById("btn-viewer-split");
    if (!splitPane) return;

    const nextActive = forceState !== undefined ? !!forceState : !this.viewerSplitActive;
    this.viewerSplitActive = nextActive;
    splitPane.style.display = nextActive ? "flex" : "none";
    if (splitBtn) {
      splitBtn.classList.toggle("btn-primary", nextActive);
      splitBtn.classList.toggle("btn-secondary", !nextActive);
    }

    if (nextActive) {
      this.initSplitSyncScroll();
      const firstSpec = this.populateSplitFileOptions();
      if (firstSpec) {
        this.loadSplitPaneFile(firstSpec);
      }
    }
  },

  populateSplitFileOptions() {
    const select = document.getElementById("viewer-split-file-select");
    if (!select) return "";
    const cur = this.currentViewingFile;
    const candidates = [];
    const seen = new Set();

    (this.openedTabs || []).forEach(t => {
      const key = `${t.archiveID}::${t.relPath}`;
      if (!seen.has(key)) {
        seen.add(key);
        candidates.push({ key, label: `[已打开] ${t.relPath}`, isCurrent: cur && cur.archiveID === t.archiveID && cur.relPath === t.relPath });
      }
    });

    (this.browserFiles || []).forEach(f => {
      if (f.is_directory) return;
      const aid = this.currentViewingArchiveID || (cur && cur.archiveID) || "";
      if (!aid) return;
      const key = `${aid}::${f.relative_path}`;
      if (!seen.has(key)) {
        seen.add(key);
        candidates.push({ key, label: f.relative_path, isCurrent: cur && cur.archiveID === aid && cur.relPath === f.relative_path });
      }
    });

    select.innerHTML = candidates.map(c => `<option value="${this.escape(c.key)}">${this.escape(c.label)}</option>`).join("");
    const preferred = candidates.find(c => !c.isCurrent) || candidates[0];
    if (preferred) {
      select.value = preferred.key;
      return preferred.key;
    }
    return "";
  },

  async loadSplitPaneFile(spec) {
    const container = document.getElementById("viewer-split-content");
    if (!container || !spec) return;
    const sepIdx = spec.indexOf("::");
    if (sepIdx <= 0) return;
    const archiveID = spec.slice(0, sepIdx);
    const relPath = spec.slice(sepIdx + 2);

    container.innerHTML = `<div style="padding: 20px; color: var(--text-dim); font-size: 12px;">正在加载 ${this.escape(relPath)}...</div>`;
    try {
      const params = new URLSearchParams({ archive_id: archiveID, path: relPath, offset: "0", limit: "500" });
      const res = await this.api(`/api/files/content?${params.toString()}`);
      const lines = (res && Array.isArray(res.lines)) ? res.lines : [];
      container.innerHTML = "";
      const frag = document.createDocumentFragment();
      lines.forEach((txt, idx) => {
        frag.appendChild(this.createLineElement(idx + 1, txt, 0));
      });
      container.appendChild(frag);
    } catch (e) {
      container.innerHTML = `<div style="padding: 20px; color: #fca5a5; font-size: 12px;">加载失败: ${this.escape(e.message)}</div>`;
    }
  },

  initSplitSyncScroll() {
    const leftPane = document.getElementById("viewer-content");
    const rightPane = document.getElementById("viewer-split-content");
    if (!leftPane || !rightPane || leftPane.dataset.splitSyncBound === "1") return;
    leftPane.dataset.splitSyncBound = "1";

    let syncing = false;
    const sync = (src, dst) => {
      if (syncing || !document.getElementById("viewer-split-sync-scroll")?.checked) return;
      syncing = true;
      const maxSrc = Math.max(1, src.scrollHeight - src.clientHeight);
      const ratio = src.scrollTop / maxSrc;
      const maxDst = Math.max(0, dst.scrollHeight - dst.clientHeight);
      dst.scrollTop = Math.round(ratio * maxDst);
      setTimeout(() => { syncing = false; }, 16);
    };

    leftPane.addEventListener("scroll", () => sync(leftPane, rightPane));
    rightPane.addEventListener("scroll", () => sync(rightPane, leftPane));
  },

  });
})();
