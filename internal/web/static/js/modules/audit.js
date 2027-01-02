/**
 * 运维审计与系统升级日志模块 (Audit & Upgrade Logs Module)
 */
Object.assign(window.app, {
  auditCurrentPage: 1,
  auditPageSize: 20,
  auditTotal: 0,
  auditLogs: [],
  upgradeLogs: [],
  activeAuditSubTab: 'audit',

  // 日期时间格式化工具 (YYYY-MM-DD HH:mm:ss)
  formatDateTime(val) {
    if (!val) return '-';
    try {
      const d = new Date(val);
      if (isNaN(d.getTime())) return String(val);
      const pad = n => String(n).padStart(2, '0');
      const year = d.getFullYear();
      const month = pad(d.getMonth() + 1);
      const day = pad(d.getDate());
      const hours = pad(d.getHours());
      const minutes = pad(d.getMinutes());
      const seconds = pad(d.getSeconds());
      return `${year}-${month}-${day} ${hours}:${minutes}:${seconds}`;
    } catch {
      return String(val);
    }
  },

  // HTML字符转义工具 (防 XSS 及异常防御)
  escapeHtml(str) {
    if (str === null || str === undefined) return '';
    return String(str).replace(/[&<>"']/g, m => ({
      '&': '&amp;',
      '<': '&lt;',
      '>': '&gt;',
      '"': '&quot;',
      "'": '&#39;',
    }[m]));
  },

  // 切换审计中心子标签页 (操作审计 vs 系统升级历史 vs IM 动作审计)
  switchAuditSubTab(subTab) {
    if (subTab === "upgrade" && !this.hasPermission("upgrade:view")) subTab = "audit";
    if (subTab === "im" && !this.hasPermission("audit:view")) subTab = "audit";
    this.activeAuditSubTab = subTab;
    const isAudit = subTab === 'audit';
    const isUpgrade = subTab === 'upgrade';
    const isIM = subTab === 'im';

    const btnAudit = document.getElementById('btn-subtab-audit-logs');
    const btnUpgrade = document.getElementById('btn-subtab-upgrade-logs');
    const btnIM = document.getElementById('btn-subtab-im-audit');
    const toggleBtn = (btn, active) => {
      if (!btn) return;
      btn.classList.toggle('active', active);
      btn.classList.toggle('btn-primary', active);
      btn.classList.toggle('btn-secondary', !active);
      if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-selected', String(active));
    };
    toggleBtn(btnAudit, isAudit);
    toggleBtn(btnUpgrade, isUpgrade);
    toggleBtn(btnIM, isIM);

    const hintEl = document.getElementById('audit-subtab-context-hint');
    const hintMap = {
      audit: '操作审计：追踪平台用户对规则、归档、AI 配置与权限的变更行为。',
      upgrade: '升级历史：回溯全集群平滑热升级包、节点状态与结果流水。',
      im: 'IM 动作审计：独立记录群聊/私聊网关触发的上传、诊断、控制与确认写入动作。'
    };
    if (hintEl) hintEl.textContent = hintMap[subTab] || hintMap.audit;

    const labelMap = {
      audit: '操作审计',
      upgrade: '升级历史',
      im: 'IM 动作审计'
    };
    if (this.activeTab === 'audit' && typeof this.setPageBreadcrumb === 'function') {
      this.setPageBreadcrumb([labelMap[subTab] || '操作审计']);
    }

    const paneAudit = document.getElementById('audit-subpane-audit');
    const paneUpgrade = document.getElementById('audit-subpane-upgrade');
    const paneIM = document.getElementById('audit-subpane-im');
    if (paneAudit) paneAudit.style.display = isAudit ? 'block' : 'none';
    if (paneUpgrade) paneUpgrade.style.display = isUpgrade ? 'block' : 'none';
    if (paneIM) paneIM.style.display = isIM ? 'block' : 'none';

    if (isAudit) {
      this.loadAuditLogs(this.auditCurrentPage);
    } else if (isUpgrade) {
      this.loadUpgradeLogs();
    } else if (isIM) {
      this.loadIMActionAudits(this.imAuditCurrentPage || 1);
    }
  },

  _auditModuleActionsMap: {},

  // 加载审计模块列表
  async loadAuditModules() {
    const sel = document.getElementById('audit-filter-module');
    if (!sel) return;
    try {
      const res = await this.api('/api/audit/modules');
      if (res.ok) {
        const modules = await res.json();
        const currentVal = sel.value;
        this._auditModuleActionsMap = {};
        sel.innerHTML = '<option value="">全部模块</option>';
        modules.forEach(m => {
          const modName = typeof m === 'object' && m !== null ? (m.name || m.module || '') : m;
          if (!modName) return;
          const opt = document.createElement('option');
          opt.value = modName;
          opt.textContent = modName;
          sel.appendChild(opt);
          if (m.actions && Array.isArray(m.actions)) {
            this._auditModuleActionsMap[modName] = m.actions;
          }
        });
        if (currentVal) sel.value = currentVal;

        if (!sel.dataset.boundActionSync) {
          sel.dataset.boundActionSync = "true";
          sel.addEventListener("change", () => this.updateAuditActionDatalist());
        }
        this.updateAuditActionDatalist();
      }
    } catch (e) {
      console.warn('加载审计模块列表失败:', e);
    }
  },

  updateAuditActionDatalist() {
    const modSel = document.getElementById('audit-filter-module');
    const actionInp = document.getElementById('audit-filter-action');
    if (!actionInp) return;
    let datalist = document.getElementById('audit-action-datalist');
    if (!datalist) {
      datalist = document.createElement('datalist');
      datalist.id = 'audit-action-datalist';
      document.body.appendChild(datalist);
      actionInp.setAttribute('list', 'audit-action-datalist');
    }
    const curMod = modSel?.value || '';
    let actions = [];
    if (curMod && this._auditModuleActionsMap[curMod]) {
      actions = this._auditModuleActionsMap[curMod];
    } else {
      const set = new Set();
      Object.values(this._auditModuleActionsMap || {}).forEach(arr => {
        if (Array.isArray(arr)) arr.forEach(a => set.add(a));
      });
      actions = Array.from(set);
    }
    datalist.innerHTML = actions.map(a => `<option value="${a}">`).join('');
  },

  // 获取审计日志筛选参数
  getAuditFilterParams(page = 1) {
    const params = new URLSearchParams();
    params.set('page', page);
    params.set('page_size', this.auditPageSize);

    const moduleVal = document.getElementById('audit-filter-module')?.value?.trim();
    if (moduleVal) params.set('module', moduleVal);

    const actionVal = document.getElementById('audit-filter-action')?.value?.trim();
    if (actionVal) params.set('action', actionVal);

    const userVal = document.getElementById('audit-filter-user')?.value?.trim();
    if (userVal) params.set('username', userVal);

    const statusVal = document.getElementById('audit-filter-status')?.value?.trim();
    if (statusVal) params.set('status', statusVal);

    const startTimeVal = document.getElementById('audit-filter-start')?.value?.trim();
    if (startTimeVal) params.set('start_time', startTimeVal);

    const endTimeVal = document.getElementById('audit-filter-end')?.value?.trim();
    if (endTimeVal) params.set('end_time', endTimeVal);

    const kwVal = document.getElementById('audit-filter-keyword')?.value?.trim();
    if (kwVal) params.set('keyword', kwVal);

    return params;
  },

  // 加载用户变更操作审计日志
  async loadAuditLogs(page = 1) {
    this.auditCurrentPage = page;
    const tbody = document.querySelector('#table-audit-logs tbody');
    if (tbody) {
      tbody.innerHTML = '<tr><td colspan="9" style="text-align: center; padding: 28px; color: var(--text-dim);">⏳ 正在检索审计日志...</td></tr>';
    }

    try {
      const params = this.getAuditFilterParams(page);
      const res = await this.api(`/api/audit/logs?${params.toString()}`);
      if (!res.ok) {
        const errTxt = await res.text();
        throw new Error(errTxt || '获取审计日志失败');
      }

      const data = await res.json();
      this.auditLogs = data.logs || data.list || [];
      this.auditTotal = data.total || 0;
      this.renderAuditLogs(this.auditLogs);
      this.renderAuditPagination();
    } catch (err) {
      if (tbody) {
        const msg = (err && err.message) ? err.message : String(err || '未知错误');
        const safeMsg = this.escapeHtml ? this.escapeHtml(msg) : msg;
        tbody.innerHTML = `<tr><td colspan="9" style="text-align: center; padding: 24px; color: #ef4444;">❌ 加载审计日志失败: ${safeMsg}</td></tr>`;
      }
    }
  },

  // 渲染操作审计日志列表
  renderAuditLogs(logs) {
    const tbody = document.querySelector('#table-audit-logs tbody');
    if (!tbody) return;

    if (!logs || logs.length === 0) {
      tbody.innerHTML = '<tr><td colspan="9" style="text-align: center; padding: 32px; color: var(--text-dim);">🍃 暂无符合筛选条件的操作审计记录</td></tr>';
      return;
    }

    const moduleColors = {
      auth: '#6366f1',
      user: '#8b5cf6',
      rule: '#ec4899',
      archive: '#0ea5e9',
      node: '#10b981',
      alarm: '#f59e0b',
      category: '#14b8a6',
      preprocess: '#06b6d4',
      ai: '#a855f7',
      noise: '#f97316',
      system: '#64748b',
      '认证授权': '#6366f1',
      '用户管理': '#8b5cf6',
      '故障规则': '#ec4899',
      '日志归档': '#0ea5e9',
      '集群节点': '#10b981',
      '告警运维': '#f59e0b',
      '服务分类': '#14b8a6',
      '预处理清洗': '#06b6d4',
      'AI知识库': '#a855f7',
      '误报治理': '#f97316',
      '系统升级': '#64748b',
      '系统与安全审计': '#64748b',
    };

    let html = '';
    logs.forEach(item => {
      const isSuccess = item.status === 'success';
      const statusBadge = isSuccess
        ? '<span class="badge" style="background: rgba(16,185,129,0.15); color: #10b981; border: 1px solid rgba(16,185,129,0.3);">成功</span>'
        : '<span class="badge" style="background: rgba(239,68,68,0.15); color: #ef4444; border: 1px solid rgba(239,68,68,0.3);">失败</span>';

      const modColor = moduleColors[item.module] || '#64748b';
      const modBadge = `<span class="badge" style="background: ${modColor}22; color: ${modColor}; border: 1px solid ${modColor}55;">${this.escapeHtml(item.module || '-')}</span>`;

      const timeVal = item.timestamp || item.created_at;
      const timeStr = timeVal ? this.formatDateTime(timeVal) : '-';
      const userRole = item.user_role || item.role || '';
      const roleStr = userRole === 'admin' ? '<span style="color: #f59e0b; font-size: 11px;">[管理员]</span>' : '<span style="color: var(--text-dim); font-size: 11px;">[用户]</span>';
      const targetDesc = item.target_desc || item.target_name || '';
      const targetStr = targetDesc ? `${this.escapeHtml(targetDesc)} <span style="font-size:11px;color:var(--text-dim);font-family:monospace;">(${this.escapeHtml(item.target_id || '')})</span>` : this.escapeHtml(item.target_id || '-');

      const detailPreview = item.detail ? (item.detail.length > 50 ? item.detail.substring(0, 48) + '...' : item.detail) : '-';

      html += `<tr>
        <td style="font-size: 12px; font-family: monospace; white-space: nowrap;">${timeStr}</td>
        <td><strong>${this.escapeHtml(item.username || '-')}</strong> ${roleStr}</td>
        <td style="font-family: monospace; font-size: 12px; color: var(--text-muted);">${this.escapeHtml(item.client_ip || '-')}</td>
        <td>${modBadge}</td>
        <td><code style="font-size: 12px;">${this.escapeHtml(item.action || '-')}</code></td>
        <td style="max-width: 200px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;" title="${this.escapeHtml(targetDesc || item.target_id || '')}">${targetStr}</td>
        <td style="max-width: 240px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 12px; color: var(--text-dim);" title="${this.escapeHtml(item.detail || '')}">${this.escapeHtml(detailPreview)}</td>
        <td>${statusBadge}</td>
        <td style="white-space: nowrap;">
          <button class="btn btn-secondary btn-xs" onclick="app.openAuditDetailModal('${item.id}')" title="查看完整操作详情与请求元数据">🔍 详情</button>
        </td>
      </tr>`;
    });

    tbody.innerHTML = html;
  },

  // 渲染分页控件
  renderAuditPagination() {
    const totalPages = Math.ceil(this.auditTotal / this.auditPageSize) || 1;
    const cur = this.auditCurrentPage;

    const pageInfo = document.getElementById('audit-pagination-info');
    if (pageInfo) {
      pageInfo.innerText = `第 ${cur} / ${totalPages} 页 (共 ${this.auditTotal} 条记录)`;
    }

    const btnPrev = document.getElementById('btn-audit-prev');
    const btnNext = document.getElementById('btn-audit-next');
    if (btnPrev) btnPrev.disabled = cur <= 1;
    if (btnNext) btnNext.disabled = cur >= totalPages;
  },

  // 切换审计日志分页
  onAuditPageChange(delta) {
    const totalPages = Math.ceil(this.auditTotal / this.auditPageSize) || 1;
    const targetPage = this.auditCurrentPage + delta;
    if (targetPage >= 1 && targetPage <= totalPages) {
      this.loadAuditLogs(targetPage);
    }
  },

  // 重置审计筛选条件
  resetAuditFilters() {
    const fields = ['audit-filter-module', 'audit-filter-action', 'audit-filter-user', 'audit-filter-status', 'audit-filter-start', 'audit-filter-end', 'audit-filter-keyword'];
    fields.forEach(id => {
      const el = document.getElementById(id);
      if (el) el.value = '';
    });
    this.loadAuditLogs(1);
  },

  // 导出审计日志为 CSV 文件
  exportAuditLogs() {
    const params = this.getAuditFilterParams(1);
    params.delete('page');
    params.delete('page_size');
    const token = localStorage.getItem('token') || '';
    const exportUrl = `/api/audit/export?${params.toString()}&token=${encodeURIComponent(token)}`;
    const a = document.createElement('a');
    a.href = exportUrl;
    a.download = `audit_logs_${new Date().toISOString().slice(0, 10)}.csv`;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
  },

  // 清空历史审计日志
  async clearAuditLogsConfirm() {
    const ok = await this.confirmModal({
      title: "清空审计日志",
      message: "⚠️ 警告：确定要清空系统中所有操作审计日志吗？",
      description: "清空后系统全部历史用户操作、变更跟踪与安全事件记录将永久被物理抹除，不可撤回！",
      type: "danger",
      confirmText: "清空所有记录",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api('/api/audit/clear', 'POST');
      if (!res.ok) {
        const txt = await res.text();
        throw new Error(txt || '清空失败');
      }
      const data = await res.json();
      this.toastSuccess(data.message || '历史审计日志已成功清空！');
      this.loadAuditLogs(1);
    } catch (e) {
      alert('清空审计日志失败: ' + e.message);
    }
  },

  // 打开单条审计日志详情弹窗
  openAuditDetailModal(logId) {
    const item = this.auditLogs.find(x => x.id === logId);
    if (!item) return;

    const timeVal = item.timestamp || item.created_at;
    const userRole = item.user_role || item.role || '-';
    const targetDesc = item.target_desc || item.target_name || '-';

    document.getElementById('audit-detail-id').innerText = item.id || '-';
    document.getElementById('audit-detail-time').innerText = timeVal ? this.formatDateTime(timeVal) : '-';
    document.getElementById('audit-detail-user').innerText = `${item.username || '-'} (${userRole})`;
    document.getElementById('audit-detail-ip').innerText = item.client_ip || '-';
    document.getElementById('audit-detail-ua').innerText = item.user_agent || '-';
    document.getElementById('audit-detail-module').innerText = item.module || '-';
    document.getElementById('audit-detail-action').innerText = item.action || '-';
    document.getElementById('audit-detail-target-id').innerText = item.target_id || '-';
    document.getElementById('audit-detail-target-desc').innerText = targetDesc;
    document.getElementById('audit-detail-duration').innerText = `${item.duration_ms || 0} ms`;

    const statusEl = document.getElementById('audit-detail-status');
    if (statusEl) {
      statusEl.innerHTML = item.status === 'success'
        ? '<span style="color: #10b981; font-weight: bold;">✅ 执行成功 (SUCCESS)</span>'
        : `<span style="color: #ef4444; font-weight: bold;">❌ 执行失败 (FAILED) - ${this.escapeHtml(item.error_msg || '')}</span>`;
    }

    const detailBox = document.getElementById('audit-detail-content');
    if (detailBox) {
      detailBox.textContent = item.detail || '(无详细参数)';
    }

    this.openModal('modal-audit-detail');
  },

  // ================= 系统升级历史模块 =================

  // 加载系统升级历史记录
  async loadUpgradeLogs() {
    const tbody = document.querySelector('#table-upgrade-logs tbody');
    if (tbody) {
      tbody.innerHTML = '<tr><td colspan="8" style="text-align: center; padding: 28px; color: var(--text-dim);">⏳ 正在加载系统平滑升级历史...</td></tr>';
    }

    try {
      const res = await this.api('/api/system/upgrade/logs?limit=50');
      if (!res.ok) {
        const errTxt = await res.text();
        throw new Error(errTxt || '获取升级历史失败');
      }

      this.upgradeLogs = await res.json() || [];
      this.renderUpgradeLogs(this.upgradeLogs);
      this.updateUpgradeOverviewStats(this.upgradeLogs);
    } catch (err) {
      if (tbody) {
        const msg = (err && err.message) ? err.message : String(err || '未知错误');
        const safeMsg = this.escapeHtml ? this.escapeHtml(msg) : msg;
        tbody.innerHTML = `<tr><td colspan="8" style="text-align: center; padding: 24px; color: #ef4444;">❌ 加载系统升级历史失败: ${safeMsg}</td></tr>`;
      }
    }
  },

  // 渲染系统升级概览统计卡片
  updateUpgradeOverviewStats(logs) {
    const statTotal = document.getElementById('upgrade-stat-total');
    const statSuccess = document.getElementById('upgrade-stat-success');
    const statLastTime = document.getElementById('upgrade-stat-last-time');

    if (statTotal) statTotal.innerText = logs.length;
    const successCount = logs.filter(l => l.status === 'success').length;
    if (statSuccess) statSuccess.innerText = `${successCount} / ${logs.length}`;
    if (statLastTime) {
      statLastTime.innerText = logs.length > 0 ? this.formatDateTime(logs[0].upgrade_time || logs[0].start_time || logs[0].created_at) : '无记录';
    }

    // 渲染升级弹窗内的简要最近升级记录
    const recentBox = document.getElementById('upgrade-recent-summary');
    if (recentBox) {
      if (logs.length === 0) {
        recentBox.innerHTML = '<span style="color: var(--text-dim); font-size: 12px;">暂无历史升级记录</span>';
      } else {
        const top3 = logs.slice(0, 3);
        let rHtml = '<div style="display: flex; flex-direction: column; gap: 6px;">';
        top3.forEach(l => {
          const statusCol = l.status === 'success' ? '#10b981' : (l.status === 'partial_success' ? '#f59e0b' : '#ef4444');
          const statusText = l.status === 'success' ? '全集群成功' : (l.status === 'partial_success' ? '部分成功' : '失败');
          rHtml += `<div style="display: flex; justify-content: space-between; align-items: center; font-size: 12px; padding: 4px 8px; background: rgba(0,0,0,0.2); border-radius: 4px;">
            <span>⏱️ ${this.formatDateTime(l.upgrade_time || l.start_time || l.created_at)} (${this.escapeHtml(l.operator || 'system')})</span>
            <span style="color: ${statusCol}; font-weight: 500;">${statusText}</span>
          </div>`;
        });
        rHtml += '</div>';
        recentBox.innerHTML = rHtml;
      }
    }
  },

  // 渲染系统升级历史表格
  renderUpgradeLogs(logs) {
    const tbody = document.querySelector('#table-upgrade-logs tbody');
    if (!tbody) return;

    if (!logs || logs.length === 0) {
      tbody.innerHTML = '<tr><td colspan="8" style="text-align: center; padding: 32px; color: var(--text-dim);">🌱 系统目前暂无升级历史记录</td></tr>';
      return;
    }

    let html = '';
    logs.forEach(item => {
      let statusBadge = '<span class="badge" style="background: rgba(16,185,129,0.15); color: #10b981; border: 1px solid rgba(16,185,129,0.3);">全量成功</span>';
      if (item.status === 'partial_success') {
        statusBadge = '<span class="badge" style="background: rgba(245,158,11,0.15); color: #f59e0b; border: 1px solid rgba(245,158,11,0.3);">部分节点成功</span>';
      } else if (item.status === 'failed') {
        statusBadge = '<span class="badge" style="background: rgba(239,68,68,0.15); color: #ef4444; border: 1px solid rgba(239,68,68,0.3);">升级失败</span>';
      }

      const mgrSuccess = item.manager_upgrade && (item.manager_upgrade.status === 'success' || item.manager_upgrade.success);
      const mgrBadge = mgrSuccess
        ? '<span style="color: #10b981; font-size: 12px;">✅ 成功</span>'
        : '<span style="color: #ef4444; font-size: 12px;">❌ 失败</span>';

      const totalWorkers = (item.worker_upgrades || []).length;
      const succWorkers = (item.worker_upgrades || []).filter(w => w.status === 'success').length;
      let workerSummary = `${succWorkers}/${totalWorkers} 成功`;
      if (totalWorkers === 0) workerSummary = '<span style="color: var(--text-dim);">无 Worker</span>';
      else if (succWorkers === totalWorkers) workerSummary = `<span style="color: #10b981;">✅ ${workerSummary}</span>`;
      else workerSummary = `<span style="color: #f59e0b;">⚠️ ${workerSummary}</span>`;

      const sizeStr = item.package_size ? (item.package_size / (1024 * 1024)).toFixed(2) + ' MB' : '-';
      const md5 = item.package_md5 || item.checksum_md5 || '';
      const md5Short = md5 ? md5.substring(0, 10) + '...' : '-';
      const versionTransition = (item.source_version || item.target_version)
        ? `<div style="font-size: 11px; margin-top: 3px; font-family: monospace; color: #a5b4fc;">
            <span>${this.escapeHtml(item.source_version || '未知')}</span> ➜ <strong style="color: #4ade80;">${this.escapeHtml(item.target_version || '未知')}</strong>
           </div>`
        : '';

      html += `<tr>
        <td style="font-size: 12px; font-family: monospace; white-space: nowrap;">${this.formatDateTime(item.upgrade_time || item.start_time || item.created_at)}</td>
        <td><strong>${this.escapeHtml(item.operator || '-')}</strong> <span style="font-size:11px;color:var(--text-dim);font-family:monospace;">(${this.escapeHtml(item.client_ip || '-')})</span></td>
        <td style="font-family: monospace; font-size: 12px;" title="${this.escapeHtml(item.package_name)}">${this.escapeHtml(item.package_name || '-')}${versionTransition}</td>
        <td style="font-size: 12px;">${sizeStr} <span style="font-size:11px;color:var(--text-dim);font-family:monospace;" title="${this.escapeHtml(md5)}">[${md5Short}]</span></td>
        <td>${mgrBadge}</td>
        <td>${workerSummary}</td>
        <td>${statusBadge}</td>
        <td style="white-space: nowrap;">
          <button class="btn btn-secondary btn-xs" onclick="app.openUpgradeDetailModal('${item.id}')" title="查看 Manager 与全节点分发升级明细">📋 升级明细</button>
        </td>
      </tr>`;
    });

    tbody.innerHTML = html;
  },

  // 打开单次升级历史详情弹窗
  async openUpgradeDetailModal(logId) {
    try {
      const res = await this.api(`/api/system/upgrade/logs/detail?id=${encodeURIComponent(logId)}`);
      if (!res.ok) {
        throw new Error('获取升级详情失败');
      }
      const log = await res.json();

      document.getElementById('upgrade-detail-id').innerText = log.id || '-';
      document.getElementById('upgrade-detail-time').innerText = this.formatDateTime(log.upgrade_time || log.start_time || log.created_at);
      document.getElementById('upgrade-detail-operator').innerText = `${log.operator || '-'} (${log.client_ip || '-'})`;
      document.getElementById('upgrade-detail-package').innerText = `${log.package_name || '-'} (${(log.package_size / 1024 / 1024).toFixed(2)} MB)`;
      document.getElementById('upgrade-detail-md5').innerText = log.package_md5 || log.checksum_md5 || '-';

      const verEl = document.getElementById('upgrade-detail-version');
      if (verEl) {
        if (log.source_version || log.target_version) {
          verEl.innerHTML = `<span>${this.escapeHtml(log.source_version || '未知')}</span> ➜ <strong style="color: #4ade80;">${this.escapeHtml(log.target_version || '未知')}</strong>`;
        } else {
          verEl.innerText = '-';
        }
      }

      const statusEl = document.getElementById('upgrade-detail-status');
      if (statusEl) {
        if (log.status === 'success') {
          statusEl.innerHTML = '<span style="color: #10b981; font-weight: bold;">✅ 全集群平滑升级成功</span>';
        } else if (log.status === 'partial_success') {
          statusEl.innerHTML = '<span style="color: #f59e0b; font-weight: bold;">⚠️ 部分节点升级成功</span>';
        } else {
          statusEl.innerHTML = '<span style="color: #ef4444; font-weight: bold;">❌ 升级失败</span>';
        }
      }

      // Manager 升级结果
      const mgrBox = document.getElementById('upgrade-detail-manager');
      if (mgrBox && log.manager_upgrade) {
        const mgr = log.manager_upgrade;
        const isMgrSucc = mgr.status === 'success' || mgr.success;
        mgrBox.innerHTML = `
          <div style="font-size: 13px; line-height: 1.8;">
            <div>状态: ${isMgrSucc ? '<strong style="color: #10b981;">✅ 升级成功</strong>' : '<strong style="color: #ef4444;">❌ 升级失败</strong>'}</div>
            <div>目标程序路径: <code style="font-size: 12px;">${this.escapeHtml(mgr.target_bin || mgr.target_binary_path || '-')}</code></div>
            <div>旧版本备份路径: <code style="font-size: 12px;">${this.escapeHtml(mgr.backup_file || mgr.backup_path || '-')}</code></div>
            ${mgr.error ? `<div style="color: #ef4444;">错误提示: ${this.escapeHtml(mgr.error)}</div>` : ''}
          </div>
        `;
      }

      // Worker 节点列表
      const workerTbody = document.querySelector('#table-upgrade-workers tbody');
      if (workerTbody) {
        const workers = log.worker_upgrades || [];
        if (workers.length === 0) {
          workerTbody.innerHTML = '<tr><td colspan="6" style="text-align: center; color: var(--text-dim); padding: 16px;">无分布式 Worker 计算节点联动升级记录</td></tr>';
        } else {
          let wHtml = '';
          workers.forEach(w => {
            const isSucc = w.status === 'success';
            const wStatus = isSucc
              ? '<span class="badge" style="background: rgba(16,185,129,0.15); color: #10b981;">成功</span>'
              : '<span class="badge" style="background: rgba(239,68,68,0.15); color: #ef4444;">失败</span>';

            const wIP = w.ip || w.node_ip || '-';
            const wPort = w.port || w.node_port || '';
            const wMsg = w.message || w.error || '正常';
            const wBackup = w.backup_file || w.backup_path || '-';

            wHtml += `<tr>
              <td><strong>${this.escapeHtml(w.node_name || '-')}</strong></td>
              <td style="font-family: monospace; font-size: 12px;">${this.escapeHtml(wIP)}:${wPort}</td>
              <td style="font-family: monospace; font-size: 11px; max-width: 180px; overflow: hidden; text-overflow: ellipsis;" title="${this.escapeHtml(wBackup)}">${this.escapeHtml(wBackup)}</td>
              <td>${wStatus}</td>
              <td style="font-size: 12px; color: ${isSucc ? 'var(--text-dim)' : '#ef4444'};">${this.escapeHtml(wMsg)}</td>
              <td style="font-size: 12px; font-family: monospace;">${w.duration_ms || 0} ms</td>
            </tr>`;
          });
          workerTbody.innerHTML = wHtml;
        }
      }

      this.openModal('modal-upgrade-detail');
    } catch (e) {
      alert('加载升级详情失败: ' + e.message);
    }
  },

  // --- IM 非查询动作独立审计日志 (im_audit_logs_v1) ---
  imAuditCurrentPage: 1,
  imAuditPageSize: 20,
  imAuditTotal: 0,
  imAuditLogs: [],

  _buildIMAuditFilterParams(includePagination = true) {
    const params = new URLSearchParams();
    if (includePagination) {
      params.set('page', String(this.imAuditCurrentPage || 1));
      params.set('page_size', String(this.imAuditPageSize || 20));
    }
    const mode = document.getElementById('im-audit-filter-mode')?.value || '';
    const category = document.getElementById('im-audit-filter-category')?.value || '';
    const status = document.getElementById('im-audit-filter-status')?.value || '';
    const username = (document.getElementById('im-audit-filter-user')?.value || '').trim();
    const groupId = (document.getElementById('im-audit-filter-group')?.value || '').trim();
    const keyword = (document.getElementById('im-audit-filter-keyword')?.value || '').trim();
    const start = document.getElementById('im-audit-filter-start')?.value || '';
    const end = document.getElementById('im-audit-filter-end')?.value || '';
    if (mode) params.set('routing_mode', mode);
    if (category) params.set('category', category);
    if (status) params.set('status', status);
    if (username) params.set('username', username);
    if (groupId) params.set('group_id', groupId);
    if (keyword) params.set('keyword', keyword);
    if (start) params.set('start_time', new Date(start).toISOString());
    if (end) params.set('end_time', new Date(end).toISOString());
    return params;
  },

  resetIMAuditFilters() {
    ['im-audit-filter-mode', 'im-audit-filter-category', 'im-audit-filter-status',
      'im-audit-filter-user', 'im-audit-filter-group', 'im-audit-filter-keyword',
      'im-audit-filter-start', 'im-audit-filter-end'].forEach(id => {
      const el = document.getElementById(id);
      if (el) el.value = '';
    });
    this.loadIMActionAudits(1);
  },

  async loadIMActionAudits(page = 1) {
    this.imAuditCurrentPage = Math.max(1, page || 1);
    const tbody = document.querySelector('#table-im-audit-logs tbody');
    if (tbody) {
      tbody.innerHTML = '<tr><td colspan="9" style="text-align: center; padding: 24px; color: var(--text-dim);">⏳ 正在加载 IM 动作审计日志...</td></tr>';
    }
    try {
      const params = this._buildIMAuditFilterParams(true);
      const res = await this.api(`/api/audit/im-actions?${params.toString()}`);
      if (!res.ok) {
        if (tbody) tbody.innerHTML = `<tr><td colspan="9" style="text-align: center; padding: 24px; color: #ef4444;">加载失败: HTTP ${res.status}</td></tr>`;
        return;
      }
      const data = await res.json();
      const logs = Array.isArray(data.logs) ? data.logs : [];
      this.imAuditLogs = logs;
      this.imAuditTotal = Number(data.total || 0);
      const stats = data.stats || {};
      const setTxt = (id, v) => {
        const el = document.getElementById(id);
        if (el) el.textContent = String(v || 0);
      };
      setTxt('im-audit-stat-total', stats.total ?? this.imAuditTotal);
      setTxt('im-audit-stat-success', stats.success);
      setTxt('im-audit-stat-failed', stats.failed);
      setTxt('im-audit-stat-denied', stats.denied);

      const totalPages = Math.max(1, Math.ceil(this.imAuditTotal / (this.imAuditPageSize || 20)));
      const infoEl = document.getElementById('im-audit-pagination-info');
      if (infoEl) infoEl.textContent = `第 ${this.imAuditCurrentPage} / ${totalPages} 页 (共 ${this.imAuditTotal} 条)`;
      const prevBtn = document.getElementById('btn-im-audit-prev');
      const nextBtn = document.getElementById('btn-im-audit-next');
      if (prevBtn) prevBtn.disabled = this.imAuditCurrentPage <= 1;
      if (nextBtn) nextBtn.disabled = this.imAuditCurrentPage >= totalPages;

      if (!tbody) return;
      if (logs.length === 0) {
        tbody.innerHTML = '<tr><td colspan="9" style="text-align: center; padding: 24px; color: var(--text-dim);">暂无符合条件的 IM 非查询动作审计记录。</td></tr>';
        return;
      }
      const statusBadge = (st) => {
        if (st === 'success') return '<span class="badge" style="background: rgba(16,185,129,0.15); color: #10b981;">success</span>';
        if (st === 'pending') return '<span class="badge" style="background: rgba(59,130,246,0.15); color: #60a5fa;">pending</span>';
        if (st === 'cancelled') return '<span class="badge" style="background: rgba(148,163,184,0.15); color: #94a3b8;">cancelled</span>';
        if (st === 'denied') return '<span class="badge" style="background: rgba(245,158,11,0.15); color: #f59e0b;">denied</span>';
        return '<span class="badge" style="background: rgba(239,68,68,0.15); color: #ef4444;">failed</span>';
      };
      tbody.innerHTML = logs.map((r, idx) => {
        const refs = [];
        if (r.pipeline_id) refs.push(`<code>${this.escapeHtml(r.pipeline_id)}</code>`);
        if (r.job_id) refs.push(`<code>${this.escapeHtml(r.job_id)}</code>`);
        if (r.archive_id) refs.push(`<code>${this.escapeHtml(r.archive_id)}</code>`);
        if (r.tool_name && r.tool_name !== r.action) refs.push(`<span style="font-size:11px;color:var(--text-dim);">tool:${this.escapeHtml(r.tool_name)}</span>`);
        const summary = r.error_msg ? `${r.error_msg}` : (r.summary || '-');
        return `<tr>
          <td style="font-family: monospace; font-size: 11.5px;">${this.escapeHtml(this.formatDateTime(r.timestamp))}</td>
          <td style="font-size: 12px;"><div>${this.escapeHtml(r.channel || 'im')}</div><div style="font-family: monospace; font-size: 11px; color: var(--text-dim);">${this.escapeHtml(r.group_id || '-')}</div></td>
          <td style="font-size: 12px;"><strong>${this.escapeHtml(r.username || r.sender_id || '-')}</strong></td>
          <td><span class="badge" style="background: rgba(56,189,248,0.12); color: #38bdf8; font-family: monospace; font-size: 11px;">${this.escapeHtml(r.routing_mode || '-')}</span></td>
          <td style="font-size: 12px;"><div style="color: var(--text-dim); font-size: 11px;">${this.escapeHtml(r.category || '-')}</div><code>${this.escapeHtml(r.action || '-')}</code></td>
          <td style="font-size: 11px;">${refs.length > 0 ? refs.join('<br>') : this.escapeHtml(r.target_id || '-')}</td>
          <td style="font-size: 12px; max-width: 240px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: ${r.error_msg ? '#ef4444' : 'inherit'};" title="${this.escapeHtml(summary)}">${this.escapeHtml(summary)}</td>
          <td>${statusBadge(r.status)}</td>
          <td><button type="button" class="btn btn-secondary btn-xs" onclick="app.showIMActionAuditDetail(${idx})">详情</button></td>
        </tr>`;
      }).join('');
    } catch (e) {
      if (tbody) tbody.innerHTML = `<tr><td colspan="9" style="text-align: center; padding: 24px; color: #ef4444;">请求异常: ${this.escapeHtml(e.message)}</td></tr>`;
    }
  },

  onIMAuditPageChange(delta) {
    const totalPages = Math.max(1, Math.ceil(this.imAuditTotal / (this.imAuditPageSize || 20)));
    const next = this.imAuditCurrentPage + delta;
    if (next >= 1 && next <= totalPages) {
      this.loadIMActionAudits(next);
    }
  },

  exportIMActionAudits() {
    const params = this._buildIMAuditFilterParams(false);
    const token = localStorage.getItem('dla_token') || this.token || '';
    const url = `/api/audit/im-actions/export?${params.toString()}&token=${encodeURIComponent(token)}`;
    window.open(url, '_blank');
  },

  async clearIMActionAuditsConfirm() {
    if (!confirm('确认清空全部 IM 动作独立审计日志？该操作不会影响系统通用操作审计表。')) return;
    try {
      const res = await this.api('/api/audit/im-actions/clear', 'POST');
      if (!res.ok) {
        alert('清空失败: HTTP ' + res.status);
        return;
      }
      this.loadIMActionAudits(1);
    } catch (e) {
      alert('清空异常: ' + e.message);
    }
  },

  showIMActionAuditDetail(idx) {
    const rec = this.imAuditLogs[idx];
    if (!rec) return;
    alert(JSON.stringify(rec, null, 2));
  },

  openIMAuditView() {
    if (typeof this.switchTab === 'function') {
      this.switchTab('audit');
    }
    this.switchAuditSubTab('im');
  },
});
