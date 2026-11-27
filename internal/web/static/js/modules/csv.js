// 分布式系统日志分析系统 - 结构化 CSV 表格浏览、筛选与排序模块

(function() {
  const app = window.app || {};
  Object.assign(app, {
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

    // 显示轻量 Toast 提示
    let toast = document.querySelector(".csv-copy-toast");
    if (!toast) {
      toast = document.createElement("div");
      toast.className = "csv-copy-toast";
      document.body.appendChild(toast);
    }
    toast.innerHTML = '<span>📋</span> <span>已复制单元格内容到剪贴板</span>';
    // 强制触发 reflow 确保过渡动画平滑
    void toast.offsetWidth;
    toast.classList.add("show");

    if (this._csvToastTimer) clearTimeout(this._csvToastTimer);
    this._csvToastTimer = setTimeout(() => {
      toast.classList.remove("show");
      setTimeout(() => {
        if (toast && !toast.classList.contains("show") && toast.parentNode) {
          toast.parentNode.removeChild(toast);
        }
      }, 250);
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
    const panesContainer = document.getElementById("viewer-panes-container");
    const txtViewer = document.getElementById("viewer-content");
    const txtSearch = document.getElementById("viewer-search-bar");
    const btn = document.getElementById("btn-toggle-csv-view");

    if (isCurrentlyTable) {
      // 切换至纯文本查看器模式
      this.csvState.active = false;
      if (wrapper) wrapper.style.display = "none";
      if (panesContainer) panesContainer.style.display = "flex";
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
      if (panesContainer) panesContainer.style.display = "none";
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

  });
})();
