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

  async doSearch(page = 1) {
    const sel = document.getElementById("search-archive-select");
    const archiveID = (this.currentViewingArchiveID) || (sel ? sel.value : "");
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
    if (btn) {
      btn.disabled = true;
      btn.innerText = "检索中...";
    }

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
      if (resCard) resCard.style.display = "block";
      const costBadge = document.getElementById("search-cost-badge");
      if (costBadge) costBadge.innerText = `耗时 ${data.cost_ms} ms`;
      const titleBadge = document.getElementById("search-result-title");
      if (titleBadge) titleBadge.innerText = `全包检索结果 (共 ${data.total_hits.toLocaleString()} 处匹配)`;

      if (keyword) {
        this.saveRecentSearch(keyword);
      }

      this.renderSearchHistogram(data.histogram, data.extracted_traces);
      this.renderSearchHits(data.hits, keyword, isRegex, caseSensitive, wholeWord);
      this.renderSearchPagination(data.total_hits, page, 50);
    } catch (e) {
      this.toastError("检索失败: " + e.message);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.innerText = "🔎 执行全包检索";
      }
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
      container.appendChild(div);
    });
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
      <div style="display: flex; align-items: center; gap: 8px; font-size: 12px; color: var(--text-dim);">
        <span>第 ${currentPage} / ${totalPages} 页</span>
        <button class="btn btn-secondary btn-xs" ${currentPage <= 1 ? 'disabled' : ''} onclick="app.doSearch(${currentPage - 1})">◀ 上一页</button>
        <button class="btn btn-secondary btn-xs" ${currentPage >= totalPages ? 'disabled' : ''} onclick="app.doSearch(${currentPage + 1})">下一页 ▶</button>
      </div>
    `;
  },

  });
})();
