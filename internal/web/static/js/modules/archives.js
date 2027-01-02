// 分布式系统日志分析系统 - 日志上传与归档包管理模块

(function() {
  const app = window.app || {};
  Object.assign(app, {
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
          (a.status === "ready" && a.diagnose_status === "running")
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

  toggleArchiveUploadPanel(forceOpen, isAuto) {
    if (typeof document === "undefined" || typeof document.getElementById !== "function") return false;
    const body = document.getElementById("archive-upload-card-body");
    const btn = document.getElementById("btn-toggle-archive-upload");
    const card = document.getElementById("archive-upload-card");
    if (!body) return false;
    const currentlyOpen = body.style.display !== "none";
    const nextOpen = typeof forceOpen === "boolean" ? forceOpen : !currentlyOpen;
    body.style.display = nextOpen ? "block" : "none";
    if (card && card.classList && typeof card.classList.toggle === "function") {
      card.classList.toggle("is-expanded", nextOpen);
    }
    if (btn) {
      if (typeof btn.setAttribute === "function") {
        btn.setAttribute("aria-expanded", nextOpen ? "true" : "false");
      }
      btn.innerText = nextOpen ? "收起上传区 ▲" : "展开上传区 ▼";
      if (btn.classList && typeof btn.classList.toggle === "function") {
        btn.classList.toggle("btn-secondary", nextOpen);
        btn.classList.toggle("btn-primary", !nextOpen);
      }
    }
    if (!isAuto) {
      this._archiveUploadManualState = nextOpen ? "open" : "closed";
    }
    return nextOpen;
  },

  renderArchives() {
    const compareByUploadTime = (a, b) => {
      const ta = Date.parse(a?.upload_time || a?.created_at || "") || 0;
      const tb = Date.parse(b?.upload_time || b?.created_at || "") || 0;
      if (ta !== tb) return ta - tb;
      return String(a?.id || "").localeCompare(String(b?.id || ""));
    };

    const renderTable = (tbodyId, isRecentOnly) => {
      const tbody = document.querySelector(tbodyId);
      if (!tbody) return;
      tbody.innerHTML = "";

      let list = isRecentOnly
        ? [...this.archives]
            .sort((a, b) => -compareByUploadTime(a, b))
            .slice(0, 5)
        : [...this.archives];

      // 按当前选定列执行排序；未指定或按上传时间列排序时默认按上传时间降序（新上传在前）
      if (!isRecentOnly) {
        if (!this.archiveSortCol || this.archiveSortCol === "created_at" || this.archiveSortCol === "upload_time") {
          const dir = this.archiveSortCol && this.archiveSortDir === "asc" ? 1 : -1;
          list.sort((a, b) => compareByUploadTime(a, b) * dir);
        } else {
          list.sort((a, b) => {
            let valA = a[this.archiveSortCol];
            let valB = b[this.archiveSortCol];
            if (valA === undefined || valA === null) valA = "";
            if (valB === undefined || valB === null) valB = "";
            if (typeof valA === "string") valA = valA.toLowerCase();
            if (typeof valB === "string") valB = valB.toLowerCase();
            let cmp = 0;
            if (valA < valB) cmp = -1;
            else if (valA > valB) cmp = 1;
            if (cmp !== 0) return this.archiveSortDir === "asc" ? cmp : -cmp;
            return -compareByUploadTime(a, b);
          });
        }
      }

      if (!isRecentOnly && this.archiveFilterText) {
        const q = this.archiveFilterText.toLowerCase();
        list = list.filter(a => {
          if (a.filename && a.filename.toLowerCase().includes(q)) return true;
          if (a.category && a.category.toLowerCase().includes(q)) return true;
          if (a.remark && a.remark.toLowerCase().includes(q)) return true;
          if (a.software_version && a.software_version.toLowerCase().includes(q)) return true;
          if (a.tags && a.tags.some(t => t.toLowerCase().includes(q))) return true;
          return false;
        });
      }

      if (list.length === 0) {
        if (!isRecentOnly && this.archiveFilterText) {
          tbody.innerHTML = `<tr><td colspan="12" style="text-align: center; color: var(--text-dim); padding: 24px;">未找到匹配 “<strong>${this.escape(this.archiveFilterText)}</strong>” 的日志包，<a href="javascript:void(0)" onclick="app.clearArchiveFilter()" style="color: var(--primary); text-decoration: underline;">点击清空筛选条件</a></td></tr>`;
        } else {
          tbody.innerHTML = `<tr><td colspan="${isRecentOnly ? 10 : 12}" style="text-align: center; color: var(--text-dim); padding: 24px;">暂无日志归档包，请点击上方“上传日志包”按钮开始分析</td></tr>`;
        }
        return;
      }

      list.forEach(a => {
        const tr = document.createElement("tr");
        const sizeMB = (a.size / (1024 * 1024)).toFixed(2);
        const isReady = a.status === "ready";
        const isFailed = a.status === "failed";
        const isDiagnosing = isReady && a.diagnose_status === "running";
        const hasReport = isReady && (a.has_report || a.diagnose_status === "completed" || !a.diagnose_status);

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
        } else if (a.status === "merging") {
          statusBadge = '<span class="badge badge-info" style="display:inline-flex; align-items:center; gap:4px;"><span style="display:inline-block; width:8px; height:8px; border:2px solid currentColor; border-right-color:transparent; border-radius:50%; animation:spin 1s linear infinite;"></span>追加合并中</span>';
        } else if (isDiagnosing) {
          statusBadge = '<span class="badge badge-info" style="display:inline-flex; align-items:center; gap:4px;"><span style="display:inline-block; width:8px; height:8px; border:2px solid currentColor; border-right-color:transparent; border-radius:50%; animation:spin 1s linear infinite;"></span>解包就绪/诊断中</span>';
        } else if (isReady) {
          statusBadge = '<span class="badge badge-success">分析就绪</span>';
        } else {
          statusBadge = '<span class="badge badge-warning">解包中...</span>';
        }

        let reportBtn = "";
        if (hasReport) {
          reportBtn = `<button class="btn btn-primary btn-sm btn-archive-report" onclick="app.viewDiagnosis('${a.id}')" title="进入AI智能诊断中心与查看根因定位">🤖 AI智能诊断</button>`;
        } else if (isDiagnosing) {
          reportBtn = `<button class="btn btn-secondary btn-sm" disabled style="opacity:0.75; cursor:wait;" title="诊断分析正在后台执行中，稍候完成后将自动开放报告">⏳ 诊断中...</button>`;
        } else if (a.diagnose_status === "failed") {
          reportBtn = `<button class="btn btn-warning btn-sm" onclick="app.retryArchive('${a.id}')" title="后台诊断发生异常，点击可重试">⚠️ 重试诊断</button>`;
        } else {
          reportBtn = `<button class="btn btn-primary btn-sm btn-archive-report" onclick="app.viewDiagnosis('${a.id}')" title="进入AI智能诊断中心与查看根因定位">🤖 AI智能诊断</button>`;
        }

        const storageNodeBadge = a.storage_node_name
          ? `<span class="badge badge-info" title="${this.escape(a.extract_path || '')}">💾 ${this.escape(a.storage_node_name)}</span>`
          : (a.assigned_worker ? `<span class="badge badge-info">${this.escape(a.assigned_worker)}</span>` : '<span class="badge badge-muted">管理节点本地</span>');

        const isManagerOrOwner = this.currentUser && (this.currentUser.role === "admin" || a.username === this.currentUser.username);
        const catName = a.category || "Generic";
        const isGeneric = catName.toLowerCase() === "generic";
        const categoryBadge = `<span class="badge ${isGeneric ? 'badge-muted' : 'badge-primary'}" style="font-size: 11px; padding: 2px 8px; font-weight: 500; cursor: pointer; display: inline-flex; align-items: center; gap: 3px;" onclick="app.setArchiveTagFilter('${this.escape(catName)}')" title="自动识别分类: ${this.escape(catName)} (点击可按此分类筛选)">🏷️ ${this.escape(catName)}</span>`;

        const versionSourceLabel = a.software_version_source === "manual" ? "手动" : (a.software_version_source === "auto" ? "自动" : "");
        let versionBadge = "";
        if (a.software_version) {
          const badgeClass = a.software_version_source === "manual" ? "badge-primary" : "badge-success";
          const versionText = `🧩 ${this.escape(a.software_version)}${versionSourceLabel ? ` (${versionSourceLabel})` : ""}`;
          if (isManagerOrOwner) {
            versionBadge = `<span class="badge ${badgeClass}" style="font-size: 10px; margin-top: 2px; cursor: pointer;" onclick="app.openEditArchiveVersionModal('${a.id}')" title="软件版本 (${versionSourceLabel || '已记录'}): ${this.escape(a.software_version)} — 点击手动编辑">${versionText} ✏️</span>`;
          } else {
            versionBadge = `<span class="badge ${badgeClass}" style="font-size: 10px; margin-top: 2px;" title="软件版本 (${versionSourceLabel || '已记录'}): ${this.escape(a.software_version)}">${versionText}</span>`;
          }
        } else if (isManagerOrOwner) {
          versionBadge = `<span class="badge badge-muted" style="font-size: 10px; margin-top: 2px; cursor: pointer; border: 1px dashed var(--border-color); background: transparent;" onclick="app.openEditArchiveVersionModal('${a.id}')" title="未设置软件版本 — 点击手动设置（手动设置后将不调用检测脚本）">🧩 设置版本 ✏️</span>`;
        }

        if (isRecentOnly) {
          const tags = Array.isArray(a.tags) ? a.tags.map(t => String(t || "").trim()).filter(Boolean) : [];
          const recentPrimaryHtml = tags.length > 0
            ? `<div style="display: flex; align-items: center; gap: 4px; flex-wrap: wrap;" title="${this.escape(`标签: ${tags.join(', ')}${a.filename ? ` | 包名: ${a.filename}` : ''}`)}">${tags.map(t => `<span class="badge-tag" onclick="app.setArchiveTagFilter('${this.escape(t)}')" title="点击筛选标签: ${this.escape(t)}">🏷️ ${this.escape(t)}</span>`).join("")}</div>`
            : `<div style="display: flex; align-items: center; gap: 4px; flex-wrap: wrap;">
                <strong class="archive-filename" title="${this.escape(a.filename)}">${this.escape(a.filename)}</strong>
                ${a.format ? `<code class="archive-format-tag">.${this.escape(a.format)}</code>` : ""}
              </div>`;
          tr.innerHTML = `
            <td>
              <div class="archive-name-cell">
                ${recentPrimaryHtml}
                ${versionBadge}
              </div>
            </td>
            <td>${categoryBadge}</td>
            <td>
              <div class="archive-scale-cell">
                <div class="scale-primary"><strong>${sizeMB} MB</strong> · ${a.file_count || 0} 文件</div>
                <div class="scale-secondary">${a.total_lines ? a.total_lines.toLocaleString() : 0} 行</div>
              </div>
            </td>
            <td>
              <div class="archive-upload-cell">
                <div class="upload-user">👤 ${this.escape(a.username || '-')}</div>
                <div class="upload-time">${new Date(a.upload_time).toLocaleString()}</div>
              </div>
            </td>
            <td>${storageNodeBadge}</td>
            <td>${statusBadge}</td>
            <td style="text-align: right;">
              <div class="archive-actions-wrapper" style="justify-content: flex-end;">
                ${isReady ? `
                  <div class="archive-actions-group">
                    ${reportBtn}
                    <button class="btn btn-warning btn-sm archive-action-desktop" onclick="app.openArchiveChartsGallery('${a.id}')" title="一览该日志包支持的所有系统时序与火焰图表，支持多节点跨机共图对比">📈 图表全景</button>
                    <button class="btn btn-secondary btn-sm archive-action-desktop" onclick="app.viewFiles('${a.id}')" title="查看解包文件目录树与在线浏览日志">📁 文件浏览</button>
                    <div class="archive-dropdown">
                      <button class="btn btn-secondary btn-sm" onclick="app.toggleArchiveDropdown(event, 'recent-${a.id}')" title="更多操作">⚙️ 更多 ▾</button>
                      <div id="archive-dropdown-menu-recent-${a.id}" class="archive-dropdown-menu">
                        <button type="button" class="archive-dropdown-item archive-dropdown-desktop-item" onclick="app.openArchiveChartsGallery('${a.id}')">📈 查看图表全景</button>
                        <button type="button" class="archive-dropdown-item archive-dropdown-desktop-item" onclick="app.viewFiles('${a.id}')">📁 在线文件浏览</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.viewFiles('${a.id}', '__search__')">🔍 全包检索与分析</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.viewExtractLogs('${a.id}')">📋 查看解压日志</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.openArchiveChatMediaModal('${a.id}')">🖼 群聊截图</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.shareArchive('${a.id}')">🔗 生成分享链接</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.openAppendArchiveModal('${a.id}')">➕ 追加日志包</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.downloadArchive('${a.id}')">📥 下载原压缩包</button>
                        ${isManagerOrOwner ? `
                          <div style="height:1px; background:var(--border-color); margin:4px 0; opacity:0.6;"></div>
                          <button type="button" class="archive-dropdown-item" onclick="app.openEditArchiveVersionModal('${a.id}')">✏️ 编辑软件版本</button>
                          <button type="button" class="archive-dropdown-item" onclick="app.openEditArchiveMetaModal('${a.id}')">🏷️ 修改标签、版本与备注</button>
                          <button type="button" class="archive-dropdown-item" onclick="app.reparseArchiveVersion('${a.id}')">🧩 重新识别版本</button>
                        ` : ''}
                      </div>
                    </div>
                  </div>
                ` : (a.status === 'failed' ? `
                  <div class="archive-actions-group">
                    <button class="btn btn-danger btn-sm" title="查看详细失败原因与解决方案" onclick="app.showArchiveError('${a.id}')">❓ 失败原因</button>
                    <button class="btn btn-secondary btn-sm" title="查看解包流水线与脚本审计日志" onclick="app.viewExtractLogs('${a.id}')">📋 解压日志</button>
                    ${isManagerOrOwner ? `<button class="btn btn-secondary btn-sm" title="编辑软件版本" onclick="app.openEditArchiveVersionModal('${a.id}')">✏️ 版本</button>` : ''}
                    ${isManagerOrOwner ? `<button class="btn btn-warning btn-sm" title="重新尝试解包与分析" onclick="app.retryArchive('${a.id}')">🔄 重试</button>` : ''}
                  </div>
                ` : `
                  <div class="archive-actions-group">
                    ${reportBtn}
                    <button class="btn btn-secondary btn-sm" title="查看解包流水线实时日志" onclick="app.viewExtractLogs('${a.id}')">📋 解压日志</button>
                    ${isManagerOrOwner ? `<button class="btn btn-secondary btn-sm" title="编辑软件版本" onclick="app.openEditArchiveVersionModal('${a.id}')">✏️ 版本</button>` : ''}
                  </div>
                `)}
              </div>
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

          const extractScriptBadge = a.applied_extract_script_name
            ? `<span class="badge badge-info" style="font-size: 10px; margin-top: 2px;" title="使用定制脚本解压: ${this.escape(a.applied_extract_script_name)}">📦 脚本: ${this.escape(a.applied_extract_script_name)}</span>`
            : "";

          tr.innerHTML = `
            <td>
              <div class="archive-name-cell">
                <div style="display: flex; align-items: center; gap: 6px; flex-wrap: wrap;">
                  ${pinBadge}
                  <strong class="archive-filename" title="${this.escape(a.filename)}">${this.escape(a.filename)}</strong>
                  ${a.format ? `<code class="archive-format-tag">.${this.escape(a.format)}</code>` : ""}
                </div>
                ${extractScriptBadge}
                ${versionBadge}
              </div>
            </td>
            <td>${categoryBadge}</td>
            <td>
              <div class="archive-tags-remark-cell">
                ${tagsHtml}
                ${remarkHtml}
              </div>
            </td>
            <td>
              <div class="archive-scale-cell">
                <div class="scale-primary"><strong>${sizeMB} MB</strong> · ${a.file_count || 0} 文件</div>
                <div class="scale-secondary">${a.total_lines ? a.total_lines.toLocaleString() : 0} 行</div>
              </div>
            </td>
            <td>
              <div class="archive-location-cell">
                ${storageNodeBadge}
              </div>
            </td>
            <td>
              <div class="archive-upload-cell">
                <div class="upload-user"><span class="badge badge-muted" style="font-size: 11px;">👤 ${this.escape(a.username || '-')}</span></div>
                <div class="upload-time">${new Date(a.upload_time).toLocaleString()}</div>
              </div>
            </td>
            <td>${statusBadge}</td>
            <td style="text-align: right;">
              <div class="archive-actions-wrapper" style="justify-content: flex-end;">
                ${isReady ? `
                  <div class="archive-actions-group">
                    ${reportBtn}
                    <button class="btn btn-warning btn-sm archive-action-desktop" onclick="app.openArchiveChartsGallery('${a.id}')" title="一览该日志包支持的所有系统时序与火焰图表，支持多节点跨机共图对比">📈 图表全景</button>
                    <button class="btn btn-secondary btn-sm archive-action-desktop" onclick="app.viewFiles('${a.id}')" title="查看解包文件目录树与在线浏览日志">📁 文件浏览</button>
                    <div class="archive-dropdown">
                      <button class="btn btn-secondary btn-sm" onclick="app.toggleArchiveDropdown(event, 'all-${a.id}')" title="更多操作与治理">⚙️ 更多 ▾</button>
                      <div id="archive-dropdown-menu-all-${a.id}" class="archive-dropdown-menu">
                        <button type="button" class="archive-dropdown-item archive-dropdown-desktop-item" onclick="app.openArchiveChartsGallery('${a.id}')">📈 查看图表全景</button>
                        <button type="button" class="archive-dropdown-item archive-dropdown-desktop-item" onclick="app.viewFiles('${a.id}')">📁 在线文件浏览</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.viewFiles('${a.id}', '__search__')">🔍 全包检索与分析</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.viewExtractLogs('${a.id}')">📋 解压流水线日志</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.openArchiveChatMediaModal('${a.id}')">🖼 群聊截图</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.shareArchive('${a.id}')">🔗 一键生成分享链接</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.openAppendArchiveModal('${a.id}')">➕ 追加日志包</button>
                        <button type="button" class="archive-dropdown-item" onclick="app.downloadArchive('${a.id}')">📥 下载原日志压缩包</button>
                        ${isManagerOrOwner ? `
                          <div style="height:1px; background:var(--border-color); margin:4px 0; opacity:0.6;"></div>
                          <button type="button" class="archive-dropdown-item" onclick="app.toggleArchivePin('${a.id}', ${!a.pinned})">${a.pinned ? '🔓 解除保护锁定' : '🔒 开启保护锁定'}</button>
                          <button type="button" class="archive-dropdown-item" onclick="app.openEditArchiveMetaModal('${a.id}')">🏷️ 修改标签、版本与备注</button>
                          <button type="button" class="archive-dropdown-item" onclick="app.openEditArchiveVersionModal('${a.id}')">✏️ 编辑软件版本</button>
                          <button type="button" class="archive-dropdown-item" onclick="app.reparseArchiveVersion('${a.id}')">🧩 重新识别版本</button>
                          <button type="button" class="archive-dropdown-item" onclick="app.redetectArchiveCategory('${a.id}')">🔄 重新检测分类</button>
                          ${this.currentUser?.role === 'admin' ? `<button type="button" class="archive-dropdown-item" onclick="app.reExtractArchive('${a.id}')">📦 重新解压归档包</button>` : ''}
                          <button type="button" class="archive-dropdown-item danger" onclick="app.deleteArchive('${a.id}')">🗑️ 删除归档包</button>
                        ` : ''}
                      </div>
                    </div>
                  </div>
                ` : (a.status === 'failed' ? `
                  <div class="archive-actions-group">
                    <button class="btn btn-danger btn-sm" title="查看详细失败原因与解决方案" onclick="app.showArchiveError('${a.id}')">❓ 失败原因</button>
                    <button class="btn btn-secondary btn-sm" title="查看解包全过程流水线日志与自定义脚本执行记录" onclick="app.viewExtractLogs('${a.id}')">📋 解压日志</button>
                    ${isManagerOrOwner ? `<button class="btn btn-secondary btn-sm" title="编辑软件版本" onclick="app.openEditArchiveVersionModal('${a.id}')">✏️ 版本</button>` : ''}
                    ${isManagerOrOwner ? `<button class="btn btn-warning btn-sm" title="重新尝试解包与分析" onclick="app.retryArchive('${a.id}')">🔄 重试</button>` : ''}
                    ${isManagerOrOwner ? `<button class="btn btn-danger btn-sm" onclick="app.deleteArchive('${a.id}')">删除</button>` : ''}
                  </div>
                ` : `
                  <div class="archive-actions-group">
                    ${reportBtn}
                    <button class="btn btn-secondary btn-sm" title="查看解包全过程流水线日志与自定义脚本执行记录" onclick="app.viewExtractLogs('${a.id}')">📋 解压日志</button>
                    ${isManagerOrOwner ? `<button class="btn btn-secondary btn-sm" title="编辑软件版本" onclick="app.openEditArchiveVersionModal('${a.id}')">✏️ 版本</button>` : ''}
                  </div>
                `)}
              </div>
            </td>
          `;
        }
        tbody.appendChild(tr);
      });
    };

    renderTable("#table-recent-archives tbody", true);
    renderTable("#table-all-archives tbody", false);

    // 列表优先策略：无归档包时自动展开上传区引导首次上传；有归档包时保持用户状态或默认折叠
    if (typeof this.toggleArchiveUploadPanel === "function") {
      const hasArchives = Array.isArray(this.archives) && this.archives.length > 0;
      if (!hasArchives && this._archiveUploadManualState !== "closed") {
        this.toggleArchiveUploadPanel(true, true);
      } else if (hasArchives && this._archiveUploadManualState === undefined) {
        this.toggleArchiveUploadPanel(false, true);
      }
    }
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

  async redetectArchiveCategory(id) {
    const a = this.archives.find(item => item.id === id);
    const fname = a ? a.filename : id;
    try {
      const res = await this.api(`/api/archives/${id}/redetect-category`, "POST");
      if (!res.ok) {
        const errText = await res.text();
        alert(`❌ 重新检测日志包 [${fname}] 分类失败: ${errText}`);
        return;
      }
      const data = await res.json();
      if (data.changed) {
        alert(`✔ 日志包 [${data.filename}] 分类已更新：\n${data.old_category} ➔ ${data.category}`);
      } else {
        alert(`✔ 日志包 [${data.filename}] 分类保持为: ${data.category} (规则匹配未发生变更)`);
      }
      this.loadArchives();
    } catch (e) {
      alert(`❌ 重新检测分类网络异常: ${e.message}`);
    }
  },

  async reExtractArchive(id) {
    const a = this.archives.find(item => item.id === id);
    const fname = a ? a.filename : id;

    const ok = await this.confirmModal({
      title: "重新定制解包与全链路诊断",
      message: `确定要对日志归档包【<strong style="color: #38bdf8;">${this.escape(fname)}</strong>】执行重新解包分析吗？`,
      description: "⚠️ <strong>操作说明与影响：</strong>系统将清空当前节点的历史解包工作区，应用最新的定制解压脚本规则重新解包，并自动调度全链路故障诊断与时序索引构建。",
      type: "warning",
      confirmText: "确定重新解压",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/archives/${id}/re-extract`, "POST");
      if (!res.ok) {
        const err = await res.json().catch(() => ({}));
        this.toast(`重新解压调度失败: ${err.error || "未知错误"}`, "error");
        return;
      }
      const data = await res.json();
      this.toast(`✔ 已重新触发定制解压流水线: ${data.message || '调度成功'}`, "success");
      this.loadArchives();
      setTimeout(() => this.loadArchives(), 2000);
      setTimeout(() => this.loadArchives(), 5000);

      // 联动打开解压流水线与脚本审计终端，让用户实时观测流水线进度
      if (typeof this.viewExtractLogs === 'function') {
        this.viewExtractLogs(id);
      }
    } catch (e) {
      this.toast("重新解压调度网络异常: " + e.message, "error");
    }
  },

  async redetectArchiveCategoryFromModal() {
    const id = document.getElementById("archive-meta-id").value;
    if (!id) return;
    const btn = document.getElementById("btn-redetect-meta-category");
    if (btn) {
      btn.disabled = true;
      btn.innerText = "⏳ 检测中...";
    }
    try {
      const res = await this.api(`/api/archives/${id}/redetect-category`, "POST");
      if (!res.ok) {
        const errText = await res.text();
        alert(`❌ 重新检测分类失败: ${errText}`);
        return;
      }
      const data = await res.json();
      const catInput = document.getElementById("archive-meta-category");
      if (catInput) {
        catInput.value = data.category || "Generic";
      }
      if (data.changed) {
        alert(`✔ 分类已更新为: ${data.category} (原分类: ${data.old_category})`);
      } else {
        alert(`✔ 当前匹配分类仍为: ${data.category}`);
      }
      this.loadArchives();
    } catch (e) {
      alert(`❌ 重新检测分类异常: ${e.message}`);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.innerText = "🔄 重新检测";
      }
    }
  },

  async redetectAllArchiveCategories() {
    const confirmed = await this.confirmModal({
      title: "重新匹配全量日志服务分类",
      message: "确定要重新检测所有已上传日志包的服务分类吗？",
      description: "系统将根据最新的服务分类识别特征（DetectPattern）对历史日志包重新进行自动匹配与归类。",
      type: "info",
      confirmText: "开始全量检测",
      cancelText: "取消"
    });
    if (!confirmed) return;

    try {
      const res = await this.api("/api/archives/redetect-categories", "POST");
      if (!res.ok) {
        const errText = await res.text();
        alert(`❌ 批量重新检测分类失败: ${errText}`);
        return;
      }
      const data = await res.json();
      let summary = `✔ ${data.message || `已完成分类重新检测！`}\n\n检测日志包总数: ${data.total}\n分类发生变更数: ${data.updated}`;
      if (data.updated > 0 && data.results) {
        const changedList = data.results.filter(r => r.changed).slice(0, 10);
        summary += `\n\n变更清单 (最多展示前 10 项):`;
        changedList.forEach(c => {
          summary += `\n• ${c.filename}: ${c.old_category} ➔ ${c.new_category}`;
        });
        if (data.updated > 10) {
          summary += `\n... 等共 ${data.updated} 个`;
        }
      }
      alert(summary);
      this.loadArchives();
    } catch (e) {
      alert(`❌ 批量重新检测分类网络异常: ${e.message}`);
    }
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

  _updateArchiveVersionSourceBadge(el, version, source) {
    if (!el) return;
    if (version && source) {
      el.innerText = source === "manual" ? "手动指定" : "自动识别";
      el.style.display = "inline-block";
    } else {
      el.style.display = "none";
    }
  },

  openEditArchiveMetaModal(id) {
    const a = this.archives.find(item => item.id === id);
    if (!a) return;
    document.getElementById("archive-meta-id").value = a.id;
    document.getElementById("archive-meta-filename").value = a.filename;
    const catInput = document.getElementById("archive-meta-category");
    if (catInput) catInput.value = a.category || "Generic";
    const tagsInput = document.getElementById("archive-meta-tags");
    tagsInput.value = (a.tags || []).join(", ");
    tagsInput.classList.remove("input-error", "input-valid");
    const tip = document.getElementById("archive-meta-tag-tip");
    if (tip) {
      tip.style.display = "none";
      tip.innerText = "";
    }
    document.getElementById("archive-meta-remark").value = a.remark || "";
    const verInput = document.getElementById("archive-meta-software-version");
    if (verInput) verInput.value = a.software_version || "";
    const verSourceBadge = document.getElementById("archive-meta-version-source");
    this._updateArchiveVersionSourceBadge(verSourceBadge, a.software_version, a.software_version_source);
    this.openModal("modal-archive-meta");
  },

  openEditArchiveVersionModal(id) {
    const a = (this.archives || []).find(item => item.id === id);
    if (!a) return;
    const idInput = document.getElementById("archive-version-id");
    if (idInput) idInput.value = a.id;
    const filenameInput = document.getElementById("archive-version-filename");
    if (filenameInput) filenameInput.value = a.filename || "";
    const verInput = document.getElementById("archive-version-input");
    if (verInput) verInput.value = a.software_version || "";
    const verSourceBadge = document.getElementById("archive-version-source");
    this._updateArchiveVersionSourceBadge(verSourceBadge, a.software_version, a.software_version_source);
    const reparseBtn = document.getElementById("btn-reparse-archive-version");
    if (reparseBtn) {
      reparseBtn.disabled = a.status !== "ready";
      if (a.status !== "ready") {
        reparseBtn.title = "日志包解包尚未就绪，暂无法执行自动识别";
      } else if (a.software_version && a.software_version_source === "manual") {
        reparseBtn.title = "当前已手动指定版本，不调用检测脚本；清空手动版本保存后可重新自动识别";
      } else {
        reparseBtn.title = "根据最新软件版本识别规则重新解析该日志包版本";
      }
    }
    this.openModal("modal-archive-version");
    setTimeout(() => verInput?.focus(), 30);
  },

  async submitArchiveVersion() {
    const id = document.getElementById("archive-version-id")?.value;
    if (!id) return;
    const verInput = document.getElementById("archive-version-input");
    const softwareVersionVal = verInput ? verInput.value.trim() : "";
    try {
      const res = await this.api(`/api/archives/${id}`, "PUT", {
        software_version: softwareVersionVal
      });
      if (!res.ok) {
        this.toastError("保存软件版本失败: " + (await res.text()));
        return;
      }
      this.closeModal("modal-archive-version");
      if (softwareVersionVal) {
        this.toastSuccess(`🧩 软件版本已手动设置为: ${softwareVersionVal}（已跳过检测脚本）`);
      } else {
        this.toastInfo("已清空手动软件版本，可通过重新识别恢复自动检测");
      }
      this.loadArchives();
    } catch (e) {
      this.toastError("保存软件版本异常: " + e.message);
    }
  },

  async _reparseIntoInputs(id, inputId, badgeId) {
    const data = await this.reparseArchiveVersion(id, true);
    if (!data) return;
    const verInput = document.getElementById(inputId);
    if (verInput) verInput.value = data.software_version || "";
    const verSourceBadge = document.getElementById(badgeId);
    this._updateArchiveVersionSourceBadge(verSourceBadge, data.software_version, data.software_version_source);
    if (data.skipped) {
      this.toastInfo(data.message || "已手动设置软件版本号，已跳过版本检测脚本");
    } else if (data.software_version) {
      this.toastSuccess(`🧩 已识别软件版本: ${data.software_version}`);
    } else {
      this.toastInfo("未匹配到启用的软件版本识别规则");
    }
  },

  async reparseArchiveVersionFromModal() {
    const id = document.getElementById("archive-meta-id").value;
    if (!id) return;
    await this._reparseIntoInputs(id, "archive-meta-software-version", "archive-meta-version-source");
  },

  async reparseArchiveVersionFromVersionModal() {
    const id = document.getElementById("archive-version-id")?.value;
    if (!id) return;
    await this._reparseIntoInputs(id, "archive-version-input", "archive-version-source");
  },

  async reparseArchiveVersion(id, silent = false) {
    try {
      const res = await this.api(`/api/archives/${id}/reparse-version`, "POST");
      if (!res.ok) {
        const msg = await res.text();
        this.toastError("重新识别版本失败: " + msg);
        return null;
      }
      const data = await res.json();
      if (!silent) {
        if (data.skipped) {
          this.toastInfo(data.message || "已手动设置软件版本号，已跳过版本检测脚本");
        } else if (data.software_version) {
          this.toastSuccess(`🧩 已识别软件版本: ${data.software_version}`);
        } else {
          this.toastInfo("未匹配到启用的软件版本识别规则");
        }
      }
      this.loadArchives();
      return data;
    } catch (e) {
      this.toastError("重新识别版本异常: " + e.message);
      return null;
    }
  },

  async submitArchiveMeta() {
    const id = document.getElementById("archive-meta-id").value;
    const tagsInput = document.getElementById("archive-meta-tags");
    const tagsVal = tagsInput ? tagsInput.value.trim() : "";
    const remarkVal = document.getElementById("archive-meta-remark").value;
    const verInput = document.getElementById("archive-meta-software-version");
    const softwareVersionVal = verInput ? verInput.value.trim() : undefined;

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

    const payload = {
      tags: tagsVal,
      remark: remarkVal
    };
    if (softwareVersionVal !== undefined) {
      payload.software_version = softwareVersionVal;
    }
    const res = await this.api(`/api/archives/${id}`, "PUT", payload);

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

  uploadFile(fileOrFiles) {
    if (!fileOrFiles) return;
    if (Array.isArray(fileOrFiles) || (typeof FileList !== "undefined" && fileOrFiles instanceof FileList)) {
      return this.uploadFiles(Array.from(fileOrFiles));
    }
    return this.uploadFiles([fileOrFiles]);
  },

  async uploadFiles(fileList) {
    const rawFiles = Array.isArray(fileList) ? fileList : (fileList ? Array.from(fileList) : []);
    const files = rawFiles.filter(f => f && f.name);
    if (files.length === 0) return;

    if (typeof this.toggleArchiveUploadPanel === "function") {
      this.toggleArchiveUploadPanel(true);
    }

    const pBox = document.getElementById("upload-progress-box");
    const pBar = document.getElementById("upload-progress-bar");
    const pPercent = document.getElementById("upload-percent");
    const pName = document.getElementById("upload-filename");
    const fileInput = document.getElementById("file-input");

    const onlineWorkers = (this.nodes || []).filter(n => n.role !== "manager" && n.status === "online");
    if (onlineWorkers.length === 0) {
      alert("⚠️ 上传失败：当前集群无任何在线可用的业务存储节点！\n\n日志包只能保存在业务存储节点上，严禁存入管理节点系统盘以避免系统盘被占满。\n请先接入并启动业务节点服务后再上传日志。");
      if (fileInput) fileInput.value = "";
      return;
    }

    const targetNodeSelect = document.getElementById("upload-target-node");
    const targetNodeID = targetNodeSelect ? targetNodeSelect.value : "auto";
    if (!targetNodeID || targetNodeID === "manager_primary" || targetNodeID === "local") {
      alert("⚠️ 上传失败：禁止选择管理节点系统盘存储日志！日志包只能保存在业务存储节点上以避免系统盘被占满。");
      if (fileInput) fileInput.value = "";
      return;
    }

    const tagsInput = document.getElementById("upload-tags");
    const remarkInput = document.getElementById("upload-remark");
    const versionInput = document.getElementById("upload-software-version");
    const tagsVal = tagsInput ? tagsInput.value.trim() : "";
    const remarkVal = remarkInput ? remarkInput.value.trim() : "";
    const versionVal = versionInput ? versionInput.value.trim() : "";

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
      if (fileInput) fileInput.value = "";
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
      if (fileInput) fileInput.value = "";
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
          if (fileInput) fileInput.value = "";
          return;
        }
      }
    } catch (e) {}

    const totalSize = files.reduce((acc, f) => acc + (f.size || 0), 0);
    const isMulti = files.length > 1;

    pBox.style.display = "block";
    if (isMulti) {
      pName.innerText = `正在合并上传: ${files[0].name} 等 ${files.length} 个压缩包 (总计: ${(totalSize / (1024 * 1024)).toFixed(2)} MB)...`;
    } else {
      pName.innerText = `正在上传: ${files[0].name} (${(files[0].size / (1024 * 1024)).toFixed(2)} MB)`;
    }
    pBar.style.width = "0%";
    pPercent.innerText = "0%";

    const fd = new FormData();
    for (const f of files) {
      fd.append("file", f);
    }
    fd.append("target_node_id", targetNodeID);
    fd.append("tags", tagsVal);
    if (remarkVal) fd.append("remark", remarkVal);
    if (versionVal) fd.append("software_version", versionVal);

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
      if (fileInput) fileInput.value = "";
      if (xhr.status >= 200 && xhr.status < 300) {
        if (isMulti) {
          this.toastSuccess(`🎉 多压缩包 [${files[0].name}] 等 ${files.length} 个文件已合并上传！后台正在解包合并与诊断...`);
        } else {
          this.toastSuccess(`🎉 日志包 [${files[0].name}] 上传成功！后台正在流式解包与诊断...`);
        }
        if (tagsInput) {
          tagsInput.value = "";
          tagsInput.classList.remove("input-error", "input-valid");
        }
        if (remarkInput) remarkInput.value = "";
        if (versionInput) versionInput.value = "";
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
      if (fileInput) fileInput.value = "";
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
    const ok = await this.confirmModal({
      title: "删除日志归档包",
      message: `确定要彻底删除日志归档包【<strong style="color: #f87171;">${this.escape(name)}</strong>】吗？`,
      description: "⚠️ <strong>高危破坏性操作：</strong>此操作将永久清理目标分布式节点上的归档包、解压缩生成的原始文本日志与时序索引，不可撤回并释放对应物理磁盘空间！",
      type: "danger",
      confirmText: "彻底删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/archives/${id}`, "DELETE");
      if (!res.ok) {
        alert("删除失败: " + (await res.text()));
        return;
      }
      this.toastSuccess(`日志归档包【${name}】已彻底删除并清理空间！`);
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
    const canRetention = this.currentUser?.role === "admin" || Boolean(this.hasPermission?.("retention:manage"));
    if (!canRetention) {
      if (typeof this.showNotification === "function") {
        this.showNotification("仅管理员或具备 retention:manage 权限的用户可查看和配置全局存储生命周期与合并规则", "warning");
      } else {
        alert("仅管理员或具备 retention:manage 权限的用户可查看和配置全局存储生命周期与合并规则");
      }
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
    const defaultMergePrefixes = Array.from(new Set(rawPrefixes.map(p => p.trim().replace(/^["'`“”‘’]+|["'`“”‘’]+$/g, '')).filter(p => p.length > 0)));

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

  viewSharedArchive() {
    const archiveID = this.shareInfo?.archive_id || this.currentViewingArchiveID;
    if (!archiveID) return;
    const filePath = this.shareInfo?.file_path || "";
    this.viewFiles(archiveID, filePath);
  },

  downloadSharedArchive() {
    const archiveID = this.shareInfo?.archive_id || this.currentViewingArchiveID;
    if (!archiveID) return;
    this.downloadArchive(archiveID);
  },

  currentExtractLogArchiveID: null,
  extractLogTimer: null,
  currentExtractLogTab: "pipeline",
  extractLogRaw: "",
  extractLogLines: [],
  extractLogFilterText: "",
  extractLogFilteredLines: [],
  extractLogWordWrap: false,
  extractLogUserScrolledUp: false,
  extractLogListenerBound: false,
  extractLogVirtual: {
    rowHeight: 19.2,
    bufferCount: 25,
    startIndex: 0,
    endIndex: 0,
    isTicking: false,
  },

  // 自定义脚本审计检索与状态
  extractScriptRawRecords: [],
  extractScriptFilterText: "",
  extractScriptStatusFilter: "all",
  extractScriptAllExpanded: false,

  async viewExtractLogs(archiveID) {
    if (!archiveID) return;
    this.currentExtractLogArchiveID = archiveID;
    this.extractLogRaw = "";
    this.extractLogLines = [];
    this.extractLogFilterText = "";
    this.extractLogFilteredLines = [];
    this.extractLogUserScrolledUp = false;
    this.extractLogVirtual.startIndex = 0;
    this.extractLogVirtual.endIndex = 0;

    this.extractScriptRawRecords = [];
    this.extractScriptFilterText = "";
    this.extractScriptStatusFilter = "all";
    this.extractScriptAllExpanded = false;

    // 清空过滤输入框
    const filterInput = document.getElementById("extract-log-filter-input");
    if (filterInput) filterInput.value = "";
    const scriptFilterInput = document.getElementById("extract-script-filter-input");
    if (scriptFilterInput) scriptFilterInput.value = "";
    const scriptStatusFilter = document.getElementById("extract-script-status-filter");
    if (scriptStatusFilter) scriptStatusFilter.value = "all";

    const a = this.archives.find(item => item.id === archiveID);
    const fname = a ? a.filename : archiveID;

    const titleEl = document.getElementById("extract-log-title");
    if (titleEl) {
      titleEl.innerText = `解压日志与审计: ${fname}`;
    }
    const metaEl = document.getElementById("extract-log-meta-info");
    if (metaEl) {
      metaEl.innerText = a ? `节点: ${a.storage_node_name || a.assigned_worker || '本地'} | 状态: ${a.status || 'unknown'}` : "";
    }

    // 默认全屏最大化沉浸展示
    const modal = document.getElementById("modal-archive-extract-log");
    if (modal) {
      modal.classList.add("maximized");
      const icon = document.getElementById("icon-extract-log-maximize");
      if (icon) icon.textContent = "🗗";
      const btn = document.getElementById("btn-extract-log-maximize");
      if (btn) btn.title = "还原窗口大小 (支持双击标题栏切换)";
    }

    this.switchExtractLogTab("pipeline");
    this.openModal("modal-archive-extract-log");
    this.calibrateExtractLogRowHeight();
    this.initExtractLogScrollListener();
    await this.refreshExtractLogs();

    // 智能自动刷新：仅当归档包处于正在解包或未完成状态时才默认开启
    const isFinished = a && (a.status === "ready" || a.status === "failed");
    const autoRefreshCb = document.getElementById("extract-log-auto-refresh");
    if (autoRefreshCb) {
      autoRefreshCb.checked = !isFinished;
    }
    this.toggleExtractLogAutoRefresh(!isFinished);
  },

  toggleExtractLogMaximize() {
    const modal = document.getElementById("modal-archive-extract-log");
    if (!modal) return;
    const isMax = modal.classList.toggle("maximized");
    const icon = document.getElementById("icon-extract-log-maximize");
    const btn = document.getElementById("btn-extract-log-maximize");
    if (icon) {
      icon.textContent = isMax ? "🗗" : "⛶";
    }
    if (btn) {
      btn.title = isMax ? "还原窗口大小 (支持双击标题栏切换)" : "最大化占满浏览器 (支持双击标题栏切换)";
    }
    // 切换窗口尺寸后立即触发虚拟滚动视口高度自适应重绘
    this.renderVirtualExtractLogs(true);
  },

  calibrateExtractLogRowHeight() {
    const tester = document.createElement("div");
    tester.style.cssText = "position: absolute; visibility: hidden; padding: 0; margin: 0; font-family: 'JetBrains Mono', 'Fira Code', Menlo, Consolas, monospace; font-size: 12px; line-height: 1.6; white-space: pre;";
    tester.textContent = "A";
    document.body.appendChild(tester);
    const h = tester.getBoundingClientRect().height || 19.2;
    document.body.removeChild(tester);
    this.extractLogVirtual.rowHeight = h;
    return h;
  },

  closeExtractLogModal() {
    if (this.extractLogTimer) {
      clearInterval(this.extractLogTimer);
      this.extractLogTimer = null;
    }
    this.closeModal("modal-archive-extract-log");
  },

  initExtractLogScrollListener() {
    const container = document.getElementById("extract-pipeline-scroll-container");
    if (!container || this.extractLogListenerBound) return;
    this.extractLogListenerBound = true;

    container.addEventListener("scroll", () => {
      const scrollDistFromBottom = container.scrollHeight - container.clientHeight - container.scrollTop;
      const atBottom = scrollDistFromBottom <= 60;
      this.extractLogUserScrolledUp = !atBottom;

      const tip = document.getElementById("extract-log-scroll-tip");
      if (tip) {
        tip.style.display = (!atBottom && this.extractLogLines.length > 50) ? "inline-flex" : "none";
      }

      // requestAnimationFrame 硬件节流驱动虚拟视口切片渲染，保障 60 FPS
      if (!this.extractLogVirtual.isTicking) {
        this.extractLogVirtual.isTicking = true;
        requestAnimationFrame(() => {
          this.renderVirtualExtractLogs();
          this.extractLogVirtual.isTicking = false;
        });
      }
    }, { passive: true });
  },

  renderVirtualExtractLogs(force = false) {
    const container = document.getElementById("extract-pipeline-scroll-container");
    const phantom = document.getElementById("extract-pipeline-phantom");
    const pre = document.getElementById("extract-pipeline-log-content");
    if (!container || !phantom || !pre) return;

    const totalLines = this.extractLogFilteredLines.length;
    const rowHeight = this.extractLogVirtual.rowHeight || 19.2;

    if (totalLines === 0) {
      phantom.style.height = "0px";
      pre.style.transform = "none";
      const kw = (this.extractLogFilterText || "").trim();
      pre.textContent = kw ? "（全局检索未找到包含此关键字的日志行）" : "（暂无解压流水线日志或解压尚未启动）";
      this.updateExtractLogStatusBadges(0, 0, 0);
      return;
    }

    // 设置幽灵支撑层高度，精确支撑原生滚动条
    const totalHeight = totalLines * rowHeight;
    phantom.style.height = `${totalHeight}px`;

    const scrollTop = container.scrollTop;
    const clientHeight = container.clientHeight || 450;
    const buffer = this.extractLogVirtual.bufferCount || 25;

    const startIndex = Math.max(0, Math.floor(scrollTop / rowHeight) - buffer);
    const endIndex = Math.min(totalLines, Math.ceil((scrollTop + clientHeight) / rowHeight) + buffer);

    if (!force && startIndex === this.extractLogVirtual.startIndex && endIndex === this.extractLogVirtual.endIndex && pre.textContent) {
      return;
    }

    this.extractLogVirtual.startIndex = startIndex;
    this.extractLogVirtual.endIndex = endIndex;

    const visibleLines = this.extractLogFilteredLines.slice(startIndex, endIndex);
    pre.textContent = visibleLines.join("\n");
    pre.style.transform = `translateY(${startIndex * rowHeight}px)`;

    this.updateExtractLogStatusBadges(totalLines, startIndex, endIndex);
  },

  updateExtractLogStatusBadges(totalLines, startIdx, endIdx) {
    const loadBadge = document.getElementById("extract-log-load-status");
    const scrollProgress = document.getElementById("extract-log-scroll-progress");

    if (loadBadge) {
      if (totalLines === 0) {
        loadBadge.className = "badge badge-secondary";
        loadBadge.innerText = "无内容";
      } else {
        loadBadge.className = "badge badge-success";
        loadBadge.innerText = `虚拟视口: ${startIdx + 1} ~ ${endIdx} 行`;
      }
    }

    if (scrollProgress) {
      if (totalLines > 0) {
        const pct = Math.min(100, Math.round((endIdx / totalLines) * 100));
        scrollProgress.style.display = "inline";
        scrollProgress.innerText = `(已浏览 ${pct}%)`;
      } else {
        scrollProgress.style.display = "none";
      }
    }
  },

  toggleExtractLogAutoRefresh(enabled) {
    if (this.extractLogTimer) {
      clearInterval(this.extractLogTimer);
      this.extractLogTimer = null;
    }
    if (enabled && this.currentExtractLogArchiveID) {
      this.extractLogTimer = setInterval(() => {
        this.refreshExtractLogs();
      }, 1500);
    }
  },

  switchExtractLogTab(tab) {
    this.currentExtractLogTab = tab;
    const btnPipe = document.getElementById("tab-btn-extract-pipeline");
    const btnScript = document.getElementById("tab-btn-extract-scripts");
    const panePipe = document.getElementById("tab-pane-extract-pipeline");
    const paneScript = document.getElementById("tab-pane-extract-scripts");

    if (tab === "scripts") {
      if (btnPipe) { btnPipe.className = "btn btn-sm btn-secondary"; }
      if (btnScript) { btnScript.className = "btn btn-sm btn-primary"; }
      if (panePipe) panePipe.style.display = "none";
      if (paneScript) {
        paneScript.style.display = "flex";
        paneScript.style.flex = "1";
        paneScript.style.minHeight = "0";
      }
    } else {
      if (btnPipe) { btnPipe.className = "btn btn-sm btn-primary"; }
      if (btnScript) { btnScript.className = "btn btn-sm btn-secondary"; }
      if (panePipe) panePipe.style.display = "flex";
      if (paneScript) paneScript.style.display = "none";
    }
  },

  async refreshExtractLogs() {
    const id = this.currentExtractLogArchiveID;
    if (!id) return;

    try {
      const res = await this.api(`/api/archives/${id}/extract-logs`);
      if (!res.ok) {
        return;
      }
      const data = await res.json();
      const rawText = data.extract_log || "（暂无解压流水线日志或解压尚未启动）";

      // 1. 内容比对：如果文本未改变，直接跳过 DOM 更新与重排，杜绝卡顿！
      if (rawText !== this.extractLogRaw) {
        const wasAtBottom = this.isExtractLogAtBottom();
        this.extractLogRaw = rawText;
        this.extractLogLines = rawText ? rawText.split("\n") : [];
        if (this.extractLogLines.length > 0 && this.extractLogLines[this.extractLogLines.length - 1] === "") {
          this.extractLogLines.pop();
        }
        this.applyExtractLogFilterAndRender(!this.extractLogUserScrolledUp && wasAtBottom ? false : true);
      }

      // 2. 状态识别：如果已进入终态 (ready / failed)，自动平滑停止轮询，释放资源
      const a = this.archives.find(item => item.id === id);
      const isFinished = (data.status === "ready" || data.status === "failed") || (a && (a.status === "ready" || a.status === "failed"));
      if (isFinished && this.extractLogTimer) {
        clearInterval(this.extractLogTimer);
        this.extractLogTimer = null;
        const autoRefreshCb = document.getElementById("extract-log-auto-refresh");
        if (autoRefreshCb) {
          autoRefreshCb.checked = false;
        }
      }

      // 3. 更新状态徽章
      const badge = document.getElementById("extract-log-status-badge");
      if (badge) {
        const curStatus = (data.status || (a ? a.status : "unknown"));
        if (curStatus === "ready") {
          badge.className = "badge badge-success";
          badge.innerText = "解包就绪";
        } else if (curStatus === "failed") {
          badge.className = "badge badge-danger";
          badge.innerText = "解包失败";
        } else {
          badge.className = "badge badge-warning";
          badge.innerText = "解包中...";
        }
      }

      // 4. 更新脚本执行记录
      const scriptRecords = data.script_records || [];
      const countEl = document.getElementById("extract-script-count");
      if (countEl) countEl.innerText = scriptRecords.length;

      this.renderExtractScriptRecords(scriptRecords);
    } catch (e) {
      console.warn("刷新解压日志失败:", e);
    }
  },

  isExtractLogAtBottom() {
    const container = document.getElementById("extract-pipeline-scroll-container");
    if (!container) return true;
    return (container.scrollHeight - container.clientHeight - container.scrollTop) <= 60;
  },

  applyExtractLogFilterAndRender(keepScroll = false) {
    const kw = (this.extractLogFilterText || "").trim().toLowerCase();
    if (!kw) {
      this.extractLogFilteredLines = this.extractLogLines;
    } else {
      this.extractLogFilteredLines = this.extractLogLines.filter(line => line.toLowerCase().includes(kw));
    }

    const totalLines = this.extractLogLines.length;
    const matchLines = this.extractLogFilteredLines.length;

    // 统计更新
    const statEl = document.getElementById("extract-log-stat-lines");
    if (statEl) {
      statEl.innerText = `总计: ${totalLines.toLocaleString()} 行`;
    }
    const filterStatEl = document.getElementById("extract-log-filter-stat");
    if (filterStatEl) {
      if (kw) {
        filterStatEl.style.display = "inline";
        filterStatEl.innerText = `| 全局匹配: ${matchLines.toLocaleString()} 行`;
      } else {
        filterStatEl.style.display = "none";
      }
    }

    const container = document.getElementById("extract-pipeline-scroll-container");
    if (container) {
      const oldScroll = container.scrollTop;
      const wasAtBottom = (container.scrollHeight - container.clientHeight - container.scrollTop) <= 60;

      this.renderVirtualExtractLogs(true);

      if (keepScroll) {
        container.scrollTop = oldScroll;
      } else if (!this.extractLogUserScrolledUp && wasAtBottom) {
        container.scrollTop = container.scrollHeight;
        this.renderVirtualExtractLogs(true);
      }
    }
  },

  scrollExtractLog(action) {
    const container = document.getElementById("extract-pipeline-scroll-container");
    if (!container) return;
    const pageDelta = container.clientHeight * 0.85;

    switch (action) {
      case "top":
        container.scrollTo({ top: 0, behavior: "smooth" });
        this.extractLogUserScrolledUp = true;
        break;
      case "bottom":
        // 瞬间跳底：直接修改 scrollTop 到最大高度，虚拟引擎在 <1ms 内切片最后 80 行，绝对不卡死！
        this.extractLogUserScrolledUp = false;
        container.scrollTo({ top: container.scrollHeight, behavior: "smooth" });
        setTimeout(() => {
          this.renderVirtualExtractLogs(true);
        }, 50);
        break;
      case "pageUp":
        container.scrollBy({ top: -pageDelta, behavior: "smooth" });
        break;
      case "pageDown":
        container.scrollBy({ top: pageDelta, behavior: "smooth" });
        break;
    }
  },

  onExtractLogFilterInput(val) {
    this.extractLogFilterText = val;
    this.applyExtractLogFilterAndRender(false);
  },

  clearExtractLogFilter() {
    const input = document.getElementById("extract-log-filter-input");
    if (input) input.value = "";
    this.onExtractLogFilterInput("");
  },

  toggleExtractLogWordWrap() {
    this.extractLogWordWrap = !this.extractLogWordWrap;
    const pre = document.getElementById("extract-pipeline-log-content");
    const wrapBtn = document.getElementById("btn-extract-log-wrap");
    if (pre) {
      pre.style.whiteSpace = this.extractLogWordWrap ? "pre-wrap" : "pre";
      pre.style.wordBreak = this.extractLogWordWrap ? "break-all" : "normal";
    }
    if (wrapBtn) {
      wrapBtn.innerText = this.extractLogWordWrap ? "↩ 换行: 开" : "↩ 换行: 关";
      wrapBtn.className = this.extractLogWordWrap ? "btn btn-sm btn-primary" : "btn btn-sm btn-secondary";
    }
    this.renderVirtualExtractLogs(true);
  },

  onExtractScriptFilterInput(val) {
    this.extractScriptFilterText = val;
    this.renderExtractScriptRecords(this.extractScriptRawRecords);
  },

  clearExtractScriptFilter() {
    const input = document.getElementById("extract-script-filter-input");
    if (input) input.value = "";
    this.onExtractScriptFilterInput("");
  },

  onExtractScriptStatusFilterChange(val) {
    this.extractScriptStatusFilter = val || "all";
    this.renderExtractScriptRecords(this.extractScriptRawRecords);
  },

  toggleAllExtractScriptOutputs() {
    this.extractScriptAllExpanded = !this.extractScriptAllExpanded;
    const btn = document.getElementById("btn-extract-script-toggle-all");
    if (btn) {
      btn.innerText = this.extractScriptAllExpanded ? "🔼 全部折叠" : "🔽 全部展开";
    }
    document.querySelectorAll(".extract-script-output-detail").forEach(el => {
      el.style.display = this.extractScriptAllExpanded ? "block" : "none";
    });
  },

  highlightScriptKeyword(text, keyword) {
    if (!text) return "";
    const safe = this.escape(text);
    if (!keyword) return safe;
    const escapedKw = typeof this.escapeRegex === "function" ? this.escapeRegex(keyword) : keyword.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    const regex = new RegExp(`(${escapedKw})`, 'gi');
    return safe.replace(regex, '<span class="highlight">$1</span>');
  },

  renderExtractScriptRecords(records) {
    this.extractScriptRawRecords = records || [];
    const container = document.getElementById("extract-scripts-list");
    if (!container) return;

    const totalCount = this.extractScriptRawRecords.length;
    const statTotalEl = document.getElementById("extract-script-stat-total");
    if (statTotalEl) {
      statTotalEl.innerText = `共 ${totalCount} 个脚本记录`;
    }

    if (!records || records.length === 0) {
      container.innerHTML = `
        <div style="text-align: center; padding: 40px 20px; color: var(--text-dim); background: var(--bg-canvas); border: 1px dashed var(--border-color); border-radius: 6px;">
          <div style="font-size: 28px; margin-bottom: 8px;">⚙️</div>
          <div style="font-size: 13px;">当前归档包未命中或未执行自定义解压脚本规则</div>
          <div style="font-size: 11px; margin-top: 4px; color: var(--text-muted);">系统已采用内置引擎或默认标准规则完成解压处理</div>
        </div>
      `;
      const filterStatEl = document.getElementById("extract-script-filter-stat");
      if (filterStatEl) filterStatEl.style.display = "none";
      return;
    }

    const kw = (this.extractScriptFilterText || "").trim().toLowerCase();
    const statusFilter = this.extractScriptStatusFilter || "all";

    // 多维全局搜索与状态筛选
    const filtered = this.extractScriptRawRecords.filter(rec => {
      const matchStatus = (statusFilter === "all") ||
        (statusFilter === "success" && rec.exit_code === 0) ||
        (statusFilter === "fail" && rec.exit_code !== 0);
      if (!matchStatus) return false;

      if (!kw) return true;

      const searchableFields = [
        rec.script_name,
        rec.interpreter,
        rec.file_pattern,
        rec.archive_pattern,
        rec.target_file,
        rec.command,
        rec.command_line,
        rec.stdout,
        rec.stderr,
        `exit ${rec.exit_code}`
      ];
      return searchableFields.some(field => field && String(field).toLowerCase().includes(kw));
    });

    const filterStatEl = document.getElementById("extract-script-filter-stat");
    if (filterStatEl) {
      if (kw || statusFilter !== "all") {
        filterStatEl.style.display = "inline";
        filterStatEl.innerText = `| 全局匹配: ${filtered.length} 个脚本`;
      } else {
        filterStatEl.style.display = "none";
      }
    }

    if (filtered.length === 0) {
      container.innerHTML = `
        <div style="text-align: center; padding: 36px 20px; color: var(--text-dim); background: var(--bg-canvas); border: 1px dashed var(--border-color); border-radius: 6px;">
          <div style="font-size: 24px; margin-bottom: 6px;">🔍</div>
          <div style="font-size: 13px; color: var(--text-muted);">未找到匹配条件的自定义脚本审计记录</div>
          <div style="font-size: 11px; margin-top: 4px; color: var(--text-muted);">请尝试更换搜索关键字或调整执行状态筛选</div>
        </div>
      `;
      return;
    }

    container.innerHTML = filtered.map((rec, idx) => {
      const isSuccess = rec.exit_code === 0;
      const statusTag = isSuccess
        ? `<span class="badge badge-success" style="font-size: 11px;">✔ 成功 (Exit 0)</span>`
        : `<span class="badge badge-danger" style="font-size: 11px;">❌ 异常退出 (Exit ${rec.exit_code})</span>`;
      const durationSec = ((rec.duration_ms || 0) / 1000).toFixed(2);

      const titleHighlighted = this.highlightScriptKeyword(rec.script_name || '自定义脚本', kw);
      const commandHighlighted = this.highlightScriptKeyword(rec.command || rec.command_line || '-', kw);
      const stdoutSafe = this.highlightScriptKeyword(rec.stdout || "（无标准输出）", kw);
      const stderrSafe = this.highlightScriptKeyword(rec.stderr || "（无标准错误）", kw);
      const patternSafe = this.highlightScriptKeyword(rec.file_pattern || rec.archive_pattern || rec.target_file || '*', kw);
      const interpreterSafe = this.highlightScriptKeyword(rec.interpreter || 'bash', kw);

      // 如果搜索关键字命中 Stdout/Stderr，或当前开启了全部展开，默认自动展开
      const stdoutHasMatch = kw && rec.stdout && rec.stdout.toLowerCase().includes(kw);
      const stderrHasMatch = kw && rec.stderr && rec.stderr.toLowerCase().includes(kw);
      const shouldAutoExpand = this.extractScriptAllExpanded || stdoutHasMatch || stderrHasMatch;

      return `
        <div style="background: var(--bg-surface); border: 1px solid ${isSuccess ? '#1e293b' : 'rgba(239, 68, 68, 0.4)'}; border-radius: 6px; padding: 14px 16px;">
          <div style="display: flex; justify-content: space-between; align-items: flex-start; margin-bottom: 10px; flex-wrap: wrap; gap: 8px;">
            <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
              <span style="font-weight: 600; font-size: 14px; color: var(--text-main);">#${idx + 1} ${titleHighlighted}</span>
              ${statusTag}
              <span class="badge badge-muted" style="font-size: 11px;">解释器: ${interpreterSafe}</span>
              <span class="badge badge-info" style="font-size: 11px;">匹配模式: ${patternSafe}</span>
            </div>
            <div style="font-size: 11px; color: var(--text-dim); display: flex; align-items: center; gap: 10px;">
              <span>⏱️ 耗时: <strong>${durationSec}s</strong></span>
              <span>🕒 ${new Date(rec.start_time).toLocaleTimeString()} ~ ${new Date(rec.end_time).toLocaleTimeString()}</span>
            </div>
          </div>

          <div style="font-size: 12px; color: var(--text-muted); margin-bottom: 8px; font-family: monospace; background: var(--bg-canvas); padding: 6px 10px; border-radius: 4px; border: 1px solid var(--border-color); overflow-x: auto;">
            <span style="color: #64748b;">$</span> ${commandHighlighted}
          </div>

          <!-- Stdout / Stderr 分栏展示 -->
          <div class="extract-script-output-detail" style="display: ${shouldAutoExpand ? 'block' : 'none'}; margin-top: 10px;">
            <div style="display: flex; flex-direction: column; gap: 8px;">
              <div>
                <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 4px;">
                  <span style="font-size: 11px; font-weight: 600; color: #38bdf8;">📤 标准输出 (Stdout):</span>
                  <button class="btn btn-sm btn-secondary" style="font-size: 10px; padding: 1px 6px;" onclick="app.copyText(decodeURIComponent('${encodeURIComponent(rec.stdout || "")}'), this)">复制 Stdout</button>
                </div>
                <pre style="background: var(--bg-canvas); border: 1px solid var(--border-color); border-radius: 4px; padding: 8px 10px; font-size: 11px; color: var(--text-muted); max-height: 180px; overflow-y: auto; white-space: pre-wrap; word-break: break-all; margin: 0;">${stdoutSafe}</pre>
              </div>

              ${rec.stderr ? `
              <div>
                <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 4px;">
                  <span style="font-size: 11px; font-weight: 600; color: #f87171;">⚠️ 标准错误 (Stderr):</span>
                  <button class="btn btn-sm btn-secondary" style="font-size: 10px; padding: 1px 6px;" onclick="app.copyText(decodeURIComponent('${encodeURIComponent(rec.stderr || "")}'), this)">复制 Stderr</button>
                </div>
                <pre style="background: #1c1017; border: 1px solid rgba(239, 68, 68, 0.3); border-radius: 4px; padding: 8px 10px; font-size: 11px; color: #fca5a5; max-height: 180px; overflow-y: auto; white-space: pre-wrap; word-break: break-all; margin: 0;">${stderrSafe}</pre>
              </div>
              ` : ''}
            </div>
          </div>
        </div>
      `;
    }).join("");
  },

  copyExtractPipelineLogs() {
    const kw = (this.extractLogFilterText || "").trim();
    const textToCopy = kw
      ? this.extractLogFilteredLines.join("\n")
      : (this.extractLogRaw || document.getElementById("extract-pipeline-log-content")?.textContent || "");
    if (!textToCopy) {
      this.toast("无内容可复制", "warning");
      return;
    }
    this.copyText(textToCopy);
  },

  copyText(text, btnElement) {
    if (!text) {
      this.toast("无内容可复制", "warning");
      return;
    }
    const oldText = btnElement ? btnElement.innerText : null;
    const doFeedback = () => {
      if (btnElement) {
        btnElement.innerText = "✔ 已复制";
        setTimeout(() => { if (btnElement) btnElement.innerText = oldText; }, 2000);
      } else {
        this.toast("✔ 已复制到剪贴板", "success");
      }
    };

    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(doFeedback).catch(() => {
        const ta = document.createElement("textarea");
        ta.value = text;
        document.body.appendChild(ta);
        ta.select();
        document.execCommand("copy");
        document.body.removeChild(ta);
        doFeedback();
      });
    } else {
      const ta = document.createElement("textarea");
      ta.value = text;
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      document.body.removeChild(ta);
      doFeedback();
    }
  },

  // 归档操作下拉菜单切换与智能视口防遮挡展示控制
  toggleArchiveDropdown(event, archiveId) {
    if (event) {
      event.preventDefault();
      event.stopPropagation();
    }
    const menuId = `archive-dropdown-menu-${archiveId}`;
    const targetMenu = document.getElementById(menuId);
    if (!targetMenu) return;

    const wasOpen = targetMenu.classList.contains("show");
    this.closeAllArchiveDropdowns();
    if (wasOpen) return;

    // 获取触发按钮元素用于精确定位
    let triggerBtn = null;
    if (event) {
      triggerBtn = event.currentTarget || (event.target && event.target.closest("button"));
    }
    if (!triggerBtn && targetMenu.parentElement) {
      triggerBtn = targetMenu.parentElement.querySelector("button");
    }

    targetMenu.classList.add("show");

    // 基于视口坐标 (Viewport Fixed Positioning) 的防遮挡与防溢出定位:
    // 向上展开时用 bottom 锚定按钮上缘、向下展开时用 top 锚定按钮下缘,
    // 高度严格钳制在该方向可用空间内,不依赖展开瞬间的菜单测高,保证不越过视口边界。
    if (triggerBtn) {
      const rect = triggerBtn.getBoundingClientRect();
      const viewportWidth = window.innerWidth;
      const viewportHeight = window.innerHeight;

      const menuWidth = Math.max(targetMenu.offsetWidth || 0, 175);
      const menuHeight = targetMenu.offsetHeight || 260;

      // 上下可用视口净空间 (保留安全边距 8px)
      const spaceBelow = viewportHeight - rect.bottom - 8;
      const spaceAbove = rect.top - 8;

      // 下方放不下完整菜单且上方更宽敞时自动向上展开 (Dropup)
      const placement = (spaceBelow < menuHeight && spaceAbove > spaceBelow) ? "top" : "bottom";
      const available = Math.floor(placement === "top" ? spaceAbove : spaceBelow);
      targetMenu.style.maxHeight = `${available}px`;
      targetMenu.style.overflowY = "auto";

      if (placement === "top") {
        targetMenu.style.bottom = `${Math.round(viewportHeight - rect.top + 4)}px`;
        targetMenu.style.top = "auto";
      } else {
        targetMenu.style.top = `${Math.round(rect.bottom + 4)}px`;
        targetMenu.style.bottom = "auto";
      }

      // 水平方向右对齐触发按钮，且自适应避免超出屏幕左右边界
      let left = rect.right - menuWidth;
      if (left + menuWidth > viewportWidth - 8) {
        left = viewportWidth - menuWidth - 8;
      }
      if (left < 8) {
        left = 8;
      }

      targetMenu.setAttribute("data-placement", placement);
      targetMenu.style.position = "fixed";
      targetMenu.style.left = `${Math.round(left)}px`;
      targetMenu.style.right = "auto";
      targetMenu.style.zIndex = "10500";
    }
  },

  closeAllArchiveDropdowns() {
    document.querySelectorAll(".archive-dropdown-menu.show").forEach(menu => {
      menu.classList.remove("show");
      menu.style.position = "";
      menu.style.top = "";
      menu.style.left = "";
      menu.style.right = "";
      menu.style.bottom = "";
      menu.style.zIndex = "";
      menu.style.maxHeight = "";
      menu.style.overflowY = "";
      menu.removeAttribute("data-placement");
    });
  },

  openAppendArchiveModal(archiveID) {
    if (!archiveID) return;
    if (this.closeAllArchiveDropdowns) this.closeAllArchiveDropdowns();
    const archive = (this.archives || []).find(a => a.id === archiveID);
    if (!archive) {
      if (this.toastInfo) this.toastInfo("未找到对应归档包记录");
      return;
    }

    const idInput = document.getElementById("append-archive-target-id");
    const nameEl = document.getElementById("append-archive-target-name");
    const revBadge = document.getElementById("append-archive-revision-badge");
    const filesInput = document.getElementById("append-archive-files");
    const progressWrap = document.getElementById("append-archive-progress-wrap");
    const historyList = document.getElementById("append-archive-history-list");

    if (idInput) idInput.value = archive.id;
    if (nameEl) nameEl.innerText = archive.filename || archive.id;
    if (revBadge) {
      const rev = archive.revision && archive.revision > 0 ? archive.revision : 1;
      revBadge.innerText = `v${rev}`;
    }
    if (filesInput) filesInput.value = "";
    if (progressWrap) progressWrap.style.display = "none";

    if (historyList) {
      const history = Array.isArray(archive.merge_history) ? archive.merge_history : [];
      if (history.length === 0) {
        historyList.innerHTML = '<div style="color: var(--text-dim);">暂无追加合并记录</div>';
      } else {
        historyList.innerHTML = history.slice().reverse().map(item => {
          const ts = item.append_time ? new Date(item.append_time).toLocaleString() : "";
          return `<div style="padding: 4px 0; border-bottom: 1px dashed rgba(255,255,255,0.08);">
            <div style="color: var(--text-main); font-weight: 500;">📦 ${this.escape(item.filename || "")}</div>
            <div style="color: var(--text-dim);">+${item.added_files || 0} 文件 · +${item.added_lines || 0} 行 · 操作人: ${this.escape(item.operator || "-")} · ${this.escape(ts)}</div>
          </div>`;
        }).join("");
      }
    }

    this.openModal("modal-append-archive");
  },

  async submitAppendArchive() {
    const archiveID = document.getElementById("append-archive-target-id")?.value;
    const filesInput = document.getElementById("append-archive-files");
    const btn = document.getElementById("btn-submit-append-archive");
    const progressWrap = document.getElementById("append-archive-progress-wrap");
    const progressBar = document.getElementById("append-archive-progress-bar");
    const progressPct = document.getElementById("append-archive-progress-pct");

    if (!archiveID || !filesInput || !filesInput.files || filesInput.files.length === 0) {
      if (this.toastInfo) this.toastInfo("请先选择至少一个待追加的压缩包");
      return;
    }

    const formData = new FormData();
    Array.from(filesInput.files).forEach(f => formData.append("files", f));

    if (btn) btn.disabled = true;
    if (progressWrap) progressWrap.style.display = "block";
    if (progressBar) progressBar.style.width = "10%";
    if (progressPct) progressPct.innerText = "上传中...";

    try {
      const res = await fetch(`/api/archives/${encodeURIComponent(archiveID)}/append`, {
        method: "POST",
        headers: this.token ? { "Authorization": `Bearer ${this.token}` } : {},
        body: formData
      });
      if (!res.ok) {
        const errText = await res.text();
        throw new Error(errText || `HTTP ${res.status}`);
      }
      if (progressBar) progressBar.style.width = "100%";
      if (progressPct) progressPct.innerText = "100%";
      this.closeModal("modal-append-archive");
      if (this.toastSuccess) this.toastSuccess("✔ 追加压缩包已提交，正在后台增量合并与更新索引");
      this.loadArchives();
    } catch (e) {
      if (this.toastError) this.toastError(`追加合并失败: ${e.message}`);
    } finally {
      if (btn) btn.disabled = false;
    }
  },

  formatChatMediaSize(bytes) {
    const n = Number(bytes) || 0;
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
    return `${(n / (1024 * 1024)).toFixed(2)} MB`;
  },

  renderArchiveChatMedia(bodyEl, archiveID, manifest) {
    if (!bodyEl) return;
    const items = Array.isArray(manifest?.items) ? manifest.items : [];
    if (items.length === 0) {
      bodyEl.innerHTML = `<div style="color: var(--text-dim); padding: 28px; text-align: center;">该归档暂未沉淀群聊截图（<code>_chat_context/media_manifest.json</code> 为空或不存在）。</div>`;
      return;
    }
    const tokenQ = this.token ? `&token=${encodeURIComponent(this.token)}` : "";
    const cards = items.map(it => {
      const imgURL = `/api/archives/${encodeURIComponent(archiveID)}/download-file?path=${encodeURIComponent(it.rel_path || "")}${tokenQ}`;
      const sender = this.escape(it.sender_name || it.sender_id || "未知发送人");
      const sentAt = this.escape(it.sent_at ? String(it.sent_at).replace("T", " ").slice(0, 19) : "");
      const ctxText = it.context_text ? `<div style="font-size:12px; color:var(--text-main); margin-top:6px; white-space:pre-wrap;">${this.escape(it.context_text)}</div>` : "";
      const vision = it.vision_summary ? `<div style="font-size:11.5px; color:var(--text-dim); margin-top:6px; padding:6px 8px; border-radius:6px; background:rgba(59,130,246,0.08);"><strong>视觉摘要：</strong>${this.escape(it.vision_summary)}</div>` : "";
      const meta = [sender, sentAt, this.formatChatMediaSize(it.size_bytes), it.width && it.height ? `${it.width}×${it.height}` : ""].filter(Boolean).join(" · ");
      return `
        <div style="border:1px solid var(--border-color); border-radius:10px; padding:10px; background:var(--surface-card, rgba(255,255,255,0.03)); display:flex; flex-direction:column; gap:6px;">
          <a href="${imgURL}" target="_blank" rel="noopener noreferrer" style="display:block; text-align:center; background:rgba(0,0,0,0.06); border-radius:6px; overflow:hidden;">
            <img src="${imgURL}" alt="${this.escape(it.image_id)}" style="max-width:100%; max-height:220px; object-fit:contain; display:block; margin:0 auto;" loading="lazy">
          </a>
          <div style="font-size:12px; font-weight:600; color:var(--text-main);"><code>${this.escape(it.image_id)}</code></div>
          <div style="font-size:11px; color:var(--text-dim);">${meta}</div>
          ${ctxText}
          ${vision}
        </div>
      `;
    }).join("");
    bodyEl.innerHTML = `<div style="display:grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap:12px;">${cards}</div>`;
  },

  async openArchiveChatMediaModal(archiveID) {
    const titleEl = document.getElementById("archive-chat-media-title");
    const bodyEl = document.getElementById("archive-chat-media-body");
    if (titleEl) titleEl.textContent = `🖼 归档群聊截图 (${archiveID})`;
    if (bodyEl) bodyEl.innerHTML = `<div style="color: var(--text-dim); padding: 24px; text-align: center;">正在加载群聊截图...</div>`;
    if (typeof this.openModal === "function") this.openModal("modal-archive-chat-media");
    try {
      const url = `/api/archives/${encodeURIComponent(archiveID)}/download-file?path=${encodeURIComponent("_chat_context/media_manifest.json")}`;
      const res = await fetch(url, {
        headers: this.token ? { "Authorization": `Bearer ${this.token}` } : {}
      });
      if (res.status === 404) {
        this.renderArchiveChatMedia(bodyEl, archiveID, { items: [] });
        return;
      }
      if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
      }
      const manifest = await res.json();
      this.renderArchiveChatMedia(bodyEl, archiveID, manifest);
    } catch (e) {
      if (bodyEl) {
        bodyEl.innerHTML = `<div style="color: var(--danger-color, #ef4444); padding: 24px; text-align: center;">加载群聊截图失败：${this.escape(e.message || String(e))}</div>`;
      }
    }
  },

  });

  // 全局交互监听：点击外部或下拉操作项关闭菜单
  document.addEventListener("click", (e) => {
    if (e.target.closest(".archive-dropdown-item")) {
      if (window.app && typeof window.app.closeAllArchiveDropdowns === "function") {
        window.app.closeAllArchiveDropdowns();
      }
    } else if (!e.target.closest(".archive-dropdown")) {
      if (window.app && typeof window.app.closeAllArchiveDropdowns === "function") {
        window.app.closeAllArchiveDropdowns();
      }
    }
  });

  // 页面或表格滚动时关闭悬浮下拉菜单，防止菜单脱离触发按钮漂移
  window.addEventListener("scroll", (e) => {
    if (e.target && e.target.closest && e.target.closest(".archive-dropdown-menu")) return;
    if (window.app && typeof window.app.closeAllArchiveDropdowns === "function") {
      window.app.closeAllArchiveDropdowns();
    }
  }, { capture: true, passive: true });

  window.addEventListener("resize", () => {
    if (window.app && typeof window.app.closeAllArchiveDropdowns === "function") {
      window.app.closeAllArchiveDropdowns();
    }
  }, { passive: true });

  window.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      if (window.app && typeof window.app.closeAllArchiveDropdowns === "function") {
        window.app.closeAllArchiveDropdowns();
      }
    }
  });
})();
