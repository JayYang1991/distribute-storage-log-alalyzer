/**
 * 组件映射 LogKB 知识库管理与小队 Stage 0 预检索定界视图模块
 */
Object.assign(window.app, {
  logkbBundles: [],

  async openLogKBModal() {
    this.openModal('modal-logkb');
    this.renderLogKBComponentSuggestions();
    await this.loadLogKBBundles();
  },

  getKnownDiagnosisComponents() {
    const set = new Set(['osd', 'mon', 'mds', 'mgr', 'rgw', 'network', 'kernel', 'storage']);
    const bindings = this.multiAgentConfig?.bindings || [];
    bindings.forEach((b) => {
      if (b && b.component) set.add(String(b.component).trim());
    });
    return Array.from(set).filter(Boolean);
  },

  renderLogKBComponentSuggestions() {
    const box = document.getElementById('logkb-component-chips');
    if (!box) return;
    const comps = this.getKnownDiagnosisComponents();
    box.innerHTML = comps.map((c) => (
      `<button type="button" class="btn btn-secondary btn-xs" style="font-size:11px;padding:2px 8px;" onclick="app.appendLogKBComponent('${this.escapeHtml(c)}')">+ ${this.escapeHtml(c)}</button>`
    )).join(' ');
  },

  appendLogKBComponent(comp) {
    const input = document.getElementById('logkb-upload-components');
    if (!input) return;
    const cur = input.value.split(',').map((s) => s.trim()).filter(Boolean);
    if (!cur.some((s) => s.toLowerCase() === String(comp).toLowerCase())) {
      cur.push(comp);
    }
    input.value = cur.join(', ');
  },

  async loadLogKBBundles() {
    const listEl = document.getElementById('logkb-bundle-list');
    if (listEl) {
      listEl.innerHTML = '<div style="color:var(--text-muted);font-size:12px;">正在加载 LogKB 知识库列表...</div>';
    }
    try {
      const resp = await fetch('/api/logkb/bundles');
      if (!resp.ok) {
        throw new Error(await resp.text() || `HTTP ${resp.status}`);
      }
      const data = await resp.json();
      this.logkbBundles = Array.isArray(data.bundles) ? data.bundles : [];
      this.renderLogKBBundleList();
    } catch (err) {
      if (listEl) {
        listEl.innerHTML = `<div style="color:#ef4444;font-size:12px;">加载失败: ${this.escapeHtml(err.message)}</div>`;
      }
    }
  },

  renderLogKBBundleList() {
    const listEl = document.getElementById('logkb-bundle-list');
    if (!listEl) return;
    if (!this.logkbBundles.length) {
      listEl.innerHTML = '<div style="color:var(--text-muted);font-size:12px;padding:12px;border:1px dashed var(--border-color);border-radius:6px;text-align:center;">暂未导入任何 LogKB 知识库包，请在上方上传 .tar.gz 或 .jsonl 知识包并映射组件。</div>';
      return;
    }
    listEl.innerHTML = this.logkbBundles.map((b) => {
      const comps = Array.isArray(b.components) ? b.components : [];
      const compBadges = comps.length
        ? comps.map((c) => `<span class="badge" style="background:rgba(56,189,248,0.15);color:#38bdf8;font-size:11px;margin-right:4px;">${this.escapeHtml(c)}</span>`).join('')
        : '<span style="color:var(--text-muted);font-size:11px;">未映射组件 (全局)</span>';
      const statusBadge = b.enabled
        ? '<span class="badge" style="background:rgba(34,197,94,0.15);color:#4ade80;font-size:11px;">已启用</span>'
        : '<span class="badge" style="background:rgba(148,163,184,0.15);color:#94a3b8;font-size:11px;">已停用</span>';
      return `
        <div class="card" style="padding:10px 12px;margin-bottom:8px;border:1px solid var(--border-color);border-radius:6px;">
          <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">
            <div>
              <strong style="font-size:13px;">${this.escapeHtml(b.name || b.id)}</strong>
              ${statusBadge}
              <span style="font-size:11px;color:var(--text-muted);margin-left:6px;">卡 ${b.card_count || 0} 条 · 向量 ${b.point_count || 0} 条 · dim=${b.dimensions || 0}</span>
            </div>
            <div style="display:flex;gap:6px;align-items:center;">
              <button type="button" class="btn btn-secondary btn-xs" onclick="app.toggleLogKBEditRow('${this.escapeHtml(b.id)}')">映射组件</button>
              <button type="button" class="btn btn-secondary btn-xs" onclick="app.toggleLogKBBundleEnabled('${this.escapeHtml(b.id)}', ${!b.enabled})">${b.enabled ? '停用' : '启用'}</button>
              <button type="button" class="btn btn-danger btn-xs" onclick="app.deleteLogKBBundle('${this.escapeHtml(b.id)}')">删除</button>
            </div>
          </div>
          <div style="margin-top:6px;font-size:12px;">映射组件: ${compBadges}</div>
          ${b.generation_id ? `<div style="margin-top:3px;font-size:11px;color:var(--text-muted);">Generation: ${this.escapeHtml(b.generation_id)}</div>` : ''}
          <div id="logkb-edit-row-${this.escapeHtml(b.id)}" style="display:none;margin-top:8px;padding-top:8px;border-top:1px dashed var(--border-color);gap:6px;align-items:center;">
            <input type="text" id="logkb-edit-comps-${this.escapeHtml(b.id)}" class="form-control" value="${this.escapeHtml(comps.join(', '))}" placeholder="逗号分隔组件名，例如 osd, bluestore" style="flex:1;font-size:12px;padding:4px 8px;" />
            <button type="button" class="btn btn-primary btn-xs" onclick="app.saveLogKBBundleComponents('${this.escapeHtml(b.id)}')">保存映射</button>
          </div>
        </div>
      `;
    }).join('');
  },

  toggleLogKBEditRow(id) {
    const row = document.getElementById(`logkb-edit-row-${id}`);
    if (!row) return;
    row.style.display = row.style.display === 'none' ? 'flex' : 'none';
  },

  async saveLogKBBundleComponents(id) {
    const input = document.getElementById(`logkb-edit-comps-${id}`);
    if (!input) return;
    const components = input.value.split(',').map((s) => s.trim()).filter(Boolean);
    try {
      const resp = await fetch(`/api/logkb/bundles/${encodeURIComponent(id)}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ components })
      });
      if (!resp.ok) throw new Error(await resp.text() || `HTTP ${resp.status}`);
      if (typeof this.showNotification === 'function') {
        this.showNotification('LogKB 组件映射已更新', 'success');
      }
      await this.loadLogKBBundles();
    } catch (err) {
      if (typeof this.showNotification === 'function') {
        this.showNotification(`更新失败: ${err.message}`, 'error');
      }
    }
  },

  async toggleLogKBBundleEnabled(id, enabled) {
    try {
      const resp = await fetch(`/api/logkb/bundles/${encodeURIComponent(id)}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: Boolean(enabled) })
      });
      if (!resp.ok) throw new Error(await resp.text() || `HTTP ${resp.status}`);
      await this.loadLogKBBundles();
    } catch (err) {
      if (typeof this.showNotification === 'function') {
        this.showNotification(`状态切换失败: ${err.message}`, 'error');
      }
    }
  },

  async deleteLogKBBundle(id) {
    try {
      const resp = await fetch(`/api/logkb/bundles/${encodeURIComponent(id)}`, { method: 'DELETE' });
      if (!resp.ok) throw new Error(await resp.text() || `HTTP ${resp.status}`);
      if (typeof this.showNotification === 'function') {
        this.showNotification('LogKB 知识库已删除', 'success');
      }
      await this.loadLogKBBundles();
    } catch (err) {
      if (typeof this.showNotification === 'function') {
        this.showNotification(`删除失败: ${err.message}`, 'error');
      }
    }
  },

  async uploadLogKBBundle() {
    const fileInput = document.getElementById('logkb-upload-file');
    const nameInput = document.getElementById('logkb-upload-name');
    const compsInput = document.getElementById('logkb-upload-components');
    const descInput = document.getElementById('logkb-upload-desc');
    const statusEl = document.getElementById('logkb-upload-status');
    const btn = document.getElementById('btn-logkb-upload');
    const file = fileInput?.files?.[0];
    if (!file) {
      if (statusEl) statusEl.textContent = '请先选择 .tar.gz 或 .jsonl 知识库文件。';
      return;
    }
    const fd = new FormData();
    fd.append('file', file);
    if (nameInput?.value?.trim()) fd.append('name', nameInput.value.trim());
    if (compsInput?.value?.trim()) fd.append('components', compsInput.value.trim());
    if (descInput?.value?.trim()) fd.append('description', descInput.value.trim());

    if (btn) btn.disabled = true;
    if (statusEl) statusEl.textContent = '正在校验并导入知识库...';
    try {
      const resp = await fetch('/api/logkb/bundles/upload', { method: 'POST', body: fd });
      if (!resp.ok) throw new Error(await resp.text() || `HTTP ${resp.status}`);
      const asset = await resp.json();
      if (fileInput) fileInput.value = '';
      if (nameInput) nameInput.value = '';
      if (descInput) descInput.value = '';
      if (statusEl) statusEl.textContent = `导入成功: ${asset.name} (${asset.card_count} 条知识卡)`;
      if (typeof this.showNotification === 'function') {
        this.showNotification(`LogKB 知识库 ${asset.name} 导入成功`, 'success');
      }
      await this.loadLogKBBundles();
    } catch (err) {
      if (statusEl) statusEl.textContent = `导入失败: ${err.message}`;
    } finally {
      if (btn) btn.disabled = false;
    }
  },

  async searchLogKBPreview() {
    const query = document.getElementById('logkb-search-query')?.value?.trim() || '';
    const component = document.getElementById('logkb-search-component')?.value?.trim() || '';
    const resEl = document.getElementById('logkb-search-results');
    if (!query) {
      if (resEl) resEl.innerHTML = '<div style="color:var(--text-muted);font-size:12px;">请输入日志报错行或故障关键词。</div>';
      return;
    }
    if (resEl) resEl.innerHTML = '<div style="color:var(--text-muted);font-size:12px;">正在执行混合检索...</div>';
    try {
      const resp = await fetch('/api/logkb/search', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ query, component, top_k: 5 })
      });
      if (!resp.ok) throw new Error(await resp.text() || `HTTP ${resp.status}`);
      const data = await resp.json();
      const candidates = Array.isArray(data.scope_candidates) ? data.scope_candidates : [];
      const hits = Array.isArray(data.hits) ? data.hits : [];
      if (!hits.length) {
        resEl.innerHTML = '<div style="color:var(--text-muted);font-size:12px;">未命中匹配的 LogKB 知识卡。</div>';
        return;
      }
      const candHtml = candidates.length
        ? `<div style="margin-bottom:8px;font-size:12px;"><strong>🎯 定界候选组件:</strong> ${candidates.map((c) => `<span class="badge" style="background:rgba(16,185,129,0.15);color:#34d399;margin-right:4px;">${this.escapeHtml(c.component)} (${Number(c.confidence_score || 0).toFixed(3)})</span>`).join('')}</div>`
        : '';
      const hitsHtml = hits.map((h) => `
        <div style="padding:8px;border:1px solid var(--border-color);border-radius:6px;margin-bottom:6px;font-size:12px;">
          <div style="display:flex;justify-content:space-between;gap:8px;flex-wrap:wrap;">
            <strong>${this.escapeHtml(h.card_id)} · ${this.escapeHtml((h.components || []).join(', ') || h.module || '通用')}</strong>
            <span style="color:var(--text-muted);">score=${Number(h.score || 0).toFixed(3)} · [${this.escapeHtml((h.matched_by || []).join(', '))}]</span>
          </div>
          ${h.raw_format ? `<div style="margin-top:4px;font-family:monospace;font-size:11px;color:var(--accent-color,#38bdf8);">${this.escapeHtml(h.raw_format)}</div>` : ''}
          ${h.direct_trigger ? `<div style="margin-top:3px;">触发: ${this.escapeHtml(h.direct_trigger)}</div>` : ''}
          ${Array.isArray(h.candidate_causes) && h.candidate_causes.length ? `<div style="margin-top:3px;color:var(--text-muted);">根因: ${this.escapeHtml(h.candidate_causes.join(' | '))}</div>` : ''}
        </div>
      `).join('');
      resEl.innerHTML = candHtml + hitsHtml;
    } catch (err) {
      if (resEl) resEl.innerHTML = `<div style="color:#ef4444;font-size:12px;">检索失败: ${this.escapeHtml(err.message)}</div>`;
    }
  },

  renderSquadLogKBPreTriage(job) {
    const card = document.getElementById('ma-squad-logkb-pretriage-card');
    const body = document.getElementById('ma-squad-logkb-pretriage-body');
    const trigger = document.getElementById('btn-squad-drawer-logkb');
    const countEl = document.getElementById('ma-drawer-logkb-count');
    const emptyEl = document.getElementById('ma-drawer-logkb-empty');
    if (!card || !body) return;
    const candidates = job?.kind === 'squad' && Array.isArray(job.logkb_pre_triage) ? job.logkb_pre_triage : [];
    if (trigger) trigger.hidden = candidates.length === 0;
    if (countEl) countEl.textContent = String(candidates.length);
    if (emptyEl) emptyEl.hidden = candidates.length > 0;
    if (!candidates.length) {
      card.hidden = true;
      body.innerHTML = '';
      return;
    }
    card.hidden = false;
    body.innerHTML = candidates.map((c) => {
      const quotePayload = `LogKB 线索 [${c.component}]: ${(c.candidate_causes || c.top_triggers || []).slice(0, 2).join('; ')}`;
      return `
      <div style="padding:8px 10px;border:1px solid rgba(56,189,248,0.28);background:rgba(56,189,248,0.06);border-radius:6px;margin-bottom:6px;font-size:12px;">
        <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">
          <strong>🎯 候选组件: ${this.escapeHtml(c.component)} <span style="font-weight:normal;color:var(--text-muted);">(${this.escapeHtml(c.bundle_name || c.bundle_id || '')})</span></strong>
          <div style="display:inline-flex;align-items:center;gap:6px;">
            <span class="badge" style="background:rgba(16,185,129,0.16);color:#34d399;font-size:11px;">置信度 ${Number(c.confidence_score || 0).toFixed(3)} · 命中 ${(c.matched_cards || []).length} 卡</span>
            <button type="button" class="ma-drawer-quote-btn" data-quote="${this.escapeHtml(quotePayload)}" onclick="app.quoteSquadContextToComposer(this.dataset.quote)">💬 引用追问</button>
          </div>
        </div>
        ${Array.isArray(c.top_triggers) && c.top_triggers.length ? `<div style="margin-top:4px;">触发特征: ${this.escapeHtml(c.top_triggers.join(' | '))}</div>` : ''}
        ${Array.isArray(c.candidate_causes) && c.candidate_causes.length ? `<div style="margin-top:2px;color:var(--text-muted);">候选根因: ${this.escapeHtml(c.candidate_causes.join(' | '))}</div>` : ''}
        ${Array.isArray(c.verify_steps) && c.verify_steps.length ? `<div style="margin-top:2px;color:var(--text-muted);">核验建议: ${this.escapeHtml(c.verify_steps.join(' | '))}</div>` : ''}
      </div>
    `;
    }).join('');
  }
});
