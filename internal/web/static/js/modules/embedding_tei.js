/**
 * Embedding 模型管理与 HuggingFace TEI CPU 托管部署模块
 */
Object.assign(window.app, {
  embeddingModels: [],
  teiDeployments: [],
  teiChunkSizeBytes: 4 * 1024 * 1024,

  async openEmbeddingTEIModal() {
    this.openModal('modal-embedding-tei');
    await this.loadTEINodeOptions();
    await Promise.all([
      this.refreshTEIPreflight(),
      this.loadEmbeddingModels(),
      this.loadTEIDeployments()
    ]);
  },

  async loadTEINodeOptions() {
    const sel = document.getElementById('tei-target-node');
    if (!sel) return;
    const prev = sel.value || 'manager';
    let html = '<option value="manager">Manager 本机</option>';
    try {
      const resp = await fetch('/api/nodes');
      if (resp && resp.ok) {
        const nodes = await resp.json();
        const list = Array.isArray(nodes) ? nodes : (nodes.nodes || []);
        list.forEach((n) => {
          if (n && n.id) {
            const label = n.status === 'online' ? '在线' : (n.status || '未知');
            html += `<option value="${this.escapeHtml(n.id)}">Worker: ${this.escapeHtml(n.id)} (${this.escapeHtml(n.ip || '')}) [${this.escapeHtml(label)}]</option>`;
          }
        });
      }
    } catch (e) {
      // ignore node list error and keep manager option
    }
    sel.innerHTML = html;
    for (let idx = 0; idx < sel.options.length; idx++) {
      if (sel.options[idx].value === prev) {
        sel.value = prev;
        break;
      }
    }
  },

  async refreshTEIPreflight() {
    const sel = document.getElementById('tei-target-node');
    const panel = document.getElementById('tei-preflight-panel');
    if (!panel) return;
    const nodeId = sel ? sel.value : 'manager';
    panel.innerHTML = '正在探测宿主机环境...';
    try {
      const resp = await fetch(`/api/embedding/tei/preflight?node_id=${encodeURIComponent(nodeId)}`);
      if (!resp.ok) {
        panel.innerHTML = `<span style="color:#f87171;">探测失败: HTTP ${resp.status}</span>`;
        return;
      }
      const data = await resp.json();
      panel.innerHTML = this.renderTEIPreflightSummary(data);
    } catch (e) {
      panel.innerHTML = `<span style="color:#f87171;">探测异常: ${this.escapeHtml(e.message)}</span>`;
    }
  },

  renderTEIPreflightSummary(data) {
    if (!data) return '';
    const avx2 = data.has_avx2 ? '✅ AVX2' : '⚠️ 无 AVX2';
    const avx512 = data.has_avx512 ? '✅ AVX-512' : '➖ 无 AVX-512';
    const docker = data.docker_available ? `✅ Docker (${this.escapeHtml(data.docker_version || 'ok')})` : '❌ 无 Docker';
    const nat = data.native_available ? '✅ 原生二进制' : '❌ 无原生二进制';
    let html = `<div>架构: <strong>${this.escapeHtml(data.arch || '')}</strong> | CPU 核数: <strong>${data.cpu_cores || 0}</strong> | 可用内存: <strong>${data.available_mem_mb || 0} MB</strong></div>`;
    html += `<div style="margin-top:4px;">指令集: ${avx2} / ${avx512} | 运行时: ${docker} | ${nat} | 推荐: <strong>${this.escapeHtml(data.recommended_mode || 'none')}</strong></div>`;
    if (Array.isArray(data.warnings) && data.warnings.length > 0) {
      html += `<div style="margin-top:4px; color:#fbbf24;">⚠️ ${data.warnings.map((w) => this.escapeHtml(w)).join('；')}</div>`;
    }
    return html;
  },

  async loadEmbeddingModels() {
    const listEl = document.getElementById('emb-models-list');
    const selEl = document.getElementById('tei-deploy-model');
    try {
      const resp = await fetch('/api/embedding/models');
      if (!resp.ok) return;
      const data = await resp.json();
      this.embeddingModels = data.models || [];
      if (selEl) {
        selEl.innerHTML = this.embeddingModels.length === 0
          ? '<option value="">请先导入模型</option>'
          : this.embeddingModels.map((m) => `<option value="${this.escapeHtml(m.id)}">${this.escapeHtml(m.name)} (dim=${m.dimensions}, ${this.escapeHtml(m.node_id || 'manager')})</option>`).join('');
      }
      if (listEl) {
        listEl.innerHTML = this.embeddingModels.length === 0
          ? '<div style="font-size:12px; color:var(--text-dim);">暂无已导入的 Embedding 模型</div>'
          : this.embeddingModels.map((m) => `
            <div style="display:flex; justify-content:space-between; align-items:center; padding:6px 8px; background:rgba(15,23,42,0.5); border-radius:4px; font-size:12px;">
              <div>
                <strong>${this.escapeHtml(m.name)}</strong>
                <span style="color:var(--text-dim); margin-left:8px;">维度: ${m.dimensions} | 类型: ${this.escapeHtml(m.model_type || '-')} | 节点: ${this.escapeHtml(m.node_id || 'manager')}</span>
              </div>
              <button type="button" class="btn btn-secondary btn-xs" onclick="app.deleteEmbeddingModel('${this.escapeHtml(m.id)}')">🗑️ 删除</button>
            </div>`).join('');
      }
    } catch (e) {
      // ignore
    }
  },

  computeChunkRanges(totalBytes, chunkSize) {
    const size = chunkSize > 0 ? chunkSize : this.teiChunkSizeBytes;
    const ranges = [];
    for (let start = 0; start < totalBytes; start += size) {
      ranges.push({ start, end: Math.min(start + size, totalBytes) });
    }
    return ranges;
  },

  async uploadEmbeddingModelChunked() {
    const fileInput = document.getElementById('emb-upload-file');
    const nameInput = document.getElementById('emb-upload-name');
    const progEl = document.getElementById('emb-upload-progress');
    const btn = document.getElementById('btn-emb-upload');
    if (!fileInput || !fileInput.files || fileInput.files.length === 0) {
      this.showToast('请选择 .tar.gz / .zip 模型压缩包', 'warning');
      return;
    }
    const file = fileInput.files[0];
    const modelName = (nameInput ? nameInput.value.trim() : '') || file.name;
    if (btn) btn.disabled = true;
    try {
      if (progEl) progEl.textContent = '初始化上传会话...';
      const initResp = await fetch('/api/embedding/models/upload/init', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: modelName, file_name: file.name })
      });
      if (!initResp.ok) throw new Error(await initResp.text());
      const { upload_id } = await initResp.json();

      const ranges = this.computeChunkRanges(file.size, this.teiChunkSizeBytes);
      for (let i = 0; i < ranges.length; i++) {
        const r = ranges[i];
        if (progEl) progEl.textContent = `上传分片 ${i + 1}/${ranges.length} (${Math.round(((i + 1) / ranges.length) * 100)}%)...`;
        const chunkResp = await fetch(`/api/embedding/models/upload/chunk?upload_id=${encodeURIComponent(upload_id)}`, {
          method: 'PUT',
          body: file.slice(r.start, r.end)
        });
        if (!chunkResp.ok) throw new Error(await chunkResp.text());
      }

      if (progEl) progEl.textContent = '正在解压并校验 HuggingFace 模型结构...';
      const compResp = await fetch('/api/embedding/models/upload/complete', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ upload_id, name: modelName })
      });
      if (!compResp.ok) throw new Error(await compResp.text());
      const asset = await compResp.json();
      if (progEl) progEl.textContent = `导入成功 (dim=${asset.dimensions})`;
      this.showToast(`模型 ${asset.name} 导入成功 (维度 ${asset.dimensions})`, 'success');
      await this.loadEmbeddingModels();
    } catch (e) {
      if (progEl) progEl.textContent = '导入失败: ' + e.message;
      this.showToast('上传模型失败: ' + e.message, 'error');
    } finally {
      if (btn) btn.disabled = false;
    }
  },

  async registerLocalEmbeddingModel() {
    const nameEl = document.getElementById('emb-local-name');
    const dirEl = document.getElementById('emb-local-dir');
    const nodeEl = document.getElementById('tei-target-node');
    const localDir = dirEl ? dirEl.value.trim() : '';
    if (!localDir) {
      this.showToast('请输入目标节点上的本地模型目录路径', 'warning');
      return;
    }
    try {
      const resp = await fetch('/api/embedding/models/register-local', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: nameEl ? nameEl.value.trim() : '',
          node_id: nodeEl ? nodeEl.value : 'manager',
          local_dir: localDir
        })
      });
      if (!resp.ok) throw new Error(await resp.text());
      const asset = await resp.json();
      this.showToast(`本地模型校验并注册成功 (维度 ${asset.dimensions})`, 'success');
      await this.loadEmbeddingModels();
    } catch (e) {
      this.showToast('注册本地模型失败: ' + e.message, 'error');
    }
  },

  async deleteEmbeddingModel(id) {
    try {
      const resp = await fetch(`/api/embedding/models?id=${encodeURIComponent(id)}`, { method: 'DELETE' });
      if (!resp.ok) throw new Error(await resp.text());
      this.showToast('模型已删除', 'success');
      await this.loadEmbeddingModels();
    } catch (e) {
      this.showToast('删除失败: ' + e.message, 'error');
    }
  },

  async deployTEIService() {
    const modelId = document.getElementById('tei-deploy-model')?.value;
    const nodeId = document.getElementById('tei-target-node')?.value || 'manager';
    const runtimeMode = document.getElementById('tei-deploy-runtime')?.value || 'auto';
    const port = parseInt(document.getElementById('tei-deploy-port')?.value || '8081', 10);
    const threads = parseInt(document.getElementById('tei-deploy-threads')?.value || '4', 10);
    if (!modelId) {
      this.showToast('请先选择要部署的 Embedding 模型', 'warning');
      return;
    }
    try {
      const resp = await fetch('/api/embedding/tei/deploy', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          model_id: modelId,
          node_id: nodeId,
          runtime_mode: runtimeMode,
          port,
          omp_num_threads: threads
        })
      });
      if (!resp.ok) throw new Error(await resp.text());
      this.showToast('TEI CPU 实例已下发启动，正在等待健康检查...', 'success');
      await this.loadTEIDeployments();
    } catch (e) {
      this.showToast('部署 TEI 失败: ' + e.message, 'error');
    }
  },

  async loadTEIDeployments() {
    const listEl = document.getElementById('tei-deployments-list');
    if (!listEl) return;
    try {
      const resp = await fetch('/api/embedding/tei/status');
      if (!resp.ok) return;
      const data = await resp.json();
      this.teiDeployments = data.deployments || [];
      if (this.teiDeployments.length === 0) {
        listEl.innerHTML = '<div style="font-size:12px; color:var(--text-dim);">暂无 TEI 部署实例</div>';
        return;
      }
      listEl.innerHTML = this.teiDeployments.map((d) => `
        <div style="display:flex; justify-content:space-between; align-items:center; padding:8px; background:rgba(30,41,59,0.7); border:1px solid var(--border-color); border-radius:4px; font-size:12px;">
          <div>
            <strong>${this.escapeHtml(d.model_name || d.model_id)}</strong>
            <span class="badge" style="margin-left:6px;">${this.escapeHtml(d.status)}</span>
            <div style="color:var(--text-dim); margin-top:2px;">节点: ${this.escapeHtml(d.node_id)} | 运行时: ${this.escapeHtml(d.actual_runtime || d.runtime_mode)} | 端点: ${this.escapeHtml(d.endpoint_url || '-')} | 维度: ${d.dimensions}</div>
          </div>
          <div style="display:flex; gap:6px;">
            <button type="button" class="btn btn-secondary btn-xs" onclick="app.testTEIDeployment('${this.escapeHtml(d.id)}')">🧪 测试</button>
            <button type="button" class="btn btn-secondary btn-xs" onclick="app.viewTEILogs('${this.escapeHtml(d.id)}')">📜 日志</button>
            <button type="button" class="btn btn-secondary btn-xs" onclick="app.copyTEILogKBConfig('${this.escapeHtml(d.id)}')">📋 logkb配置</button>
            <button type="button" class="btn btn-secondary btn-xs" onclick="app.stopTEIDeployment('${this.escapeHtml(d.id)}')">⏹️ 停止</button>
          </div>
        </div>`).join('');
    } catch (e) {
      // ignore
    }
  },

  async stopTEIDeployment(id) {
    try {
      const resp = await fetch('/api/embedding/tei/stop', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id })
      });
      if (!resp.ok) throw new Error(await resp.text());
      this.showToast('TEI 实例已停止', 'success');
      await this.loadTEIDeployments();
    } catch (e) {
      this.showToast('停止失败: ' + e.message, 'error');
    }
  },

  async testTEIDeployment(id) {
    try {
      const resp = await fetch('/api/embedding/tei/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id })
      });
      if (!resp.ok) throw new Error(await resp.text());
      const res = await resp.json();
      if (res.ok && res.dimension_ok) {
        this.showToast(`TEI 连通正常！延迟 ${res.latency_ms}ms，维度 ${res.dimensions}`, 'success');
      } else {
        this.showToast(`TEI 测试未通过: ${res.error_message || '未知错误'}`, 'error');
      }
    } catch (e) {
      this.showToast('测试请求失败: ' + e.message, 'error');
    }
  },

  async viewTEILogs(id) {
    const box = document.getElementById('tei-logs-box');
    if (!box) return;
    try {
      const resp = await fetch(`/api/embedding/tei/logs?id=${encodeURIComponent(id)}`);
      if (!resp.ok) throw new Error(await resp.text());
      const data = await resp.json();
      box.style.display = 'block';
      box.textContent = (data.lines || []).join('\n') || '(暂无日志)';
    } catch (e) {
      this.showToast('获取日志失败: ' + e.message, 'error');
    }
  },

  async copyTEILogKBConfig(id) {
    try {
      const resp = await fetch(`/api/embedding/tei/logkb-config?id=${encodeURIComponent(id)}`);
      if (!resp.ok) throw new Error(await resp.text());
      const cfg = await resp.json();
      const text = JSON.stringify(cfg, null, 2);
      let copied = false;
      if (navigator.clipboard && navigator.clipboard.writeText) {
        try {
          await navigator.clipboard.writeText(text);
          copied = true;
        } catch (clipErr) {
          copied = false;
        }
      }
      if (copied) {
        this.showToast('已复制 logkb Embedding 配置到剪贴板', 'success');
      } else {
        const box = document.getElementById('tei-logs-box');
        if (box) {
          box.style.display = 'block';
          box.textContent = text;
        }
        this.showToast('剪贴板不可用，已在下方日志区展示 logkb Embedding 配置', 'info');
      }
    } catch (e) {
      this.showToast('获取配置失败: ' + e.message, 'error');
    }
  }
});
