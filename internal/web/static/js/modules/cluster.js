// 分布式系统日志分析系统 - 集群与运维模块 (HA, 节点管理, 用户与存储空间)

(function() {
  const app = window.app || {};
  Object.assign(app, {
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
    const ok = await this.confirmModal({
      title: "高可用主备倒换",
      message: "⚠️ 确定要执行管理组件主备平滑倒换吗？",
      description: "当前主节点将降级为备用待命节点，对端备节点将晋升为 Active 主节点接管全部集群读写调度。",
      type: "warning",
      confirmText: "确认倒换",
      cancelText: "取消"
    });
    if (!ok) return;

    const btn = document.getElementById("btn-ha-switchover");
    btn.disabled = true;
    btn.innerText = "倒换中...";
    try {
      const res = await this.api("/api/ha/switchover", "POST");
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      this.toastSuccess("✅ " + data.message);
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
    // 兼容调用方以 options 对象形式传参: api(url, { method, headers, body, ... })
    if (typeof method === "object" && method !== null) {
      const opt = method;
      method = opt.method || "GET";
      body = opt.body !== undefined ? opt.body : null;
      options = { ...opt };
      delete options.method;
      delete options.body;
    }
    const permission = this.configurationWritePermission?.(url, method, body);
    if (permission && !this.hasConfigurationPermission(permission)) throw new Error("无此配置的变更权限，请联系管理员单独授权。");
    const headers = options.headers || {};
    if (this.token) {
      headers["Authorization"] = `Bearer ${this.token}`;
    }
    if (this.shareToken) {
      headers["X-Share-Token"] = this.shareToken;
    }
    if (body && !(body instanceof FormData)) {
      if (typeof body !== "string") {
        headers["Content-Type"] = "application/json";
        body = JSON.stringify(body);
      } else if (!headers["Content-Type"]) {
        headers["Content-Type"] = "application/json";
      }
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
        if (typeof this.loadSandboxImages === "function") {
          this.loadSandboxImages();
        }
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
      const isDiskWaiting = n.status === "disk_waiting";
      const statusBadge = isOnline
        ? '<span class="badge badge-success">在线</span>'
        : isDiskWaiting
        ? '<span class="badge badge-warning" style="background:#f59e0b; color:#fff;" title="磁盘未就绪或挂载失败，已暂停写入并保护系统盘">💾 磁盘未就绪</span>'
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
      
      let diskHtml = "";
      if (isDiskWaiting || (n.disk_device && (!n.resource || n.resource.disk_total_mb === 0))) {
        diskHtml = `<div style="color: #ef4444; font-weight: 600;">⚠️ 磁盘未就绪 (0 MB)</div><div style="font-size: 11px; color: var(--text-muted);">挂载点异常，等待动态挂载</div>`;
      } else if (n.resource && n.resource.disk_total_mb > 0) {
        diskHtml = `<div><strong>${freeStr} 可用</strong></div><div style="font-size: 11px; color: var(--text-muted);">已用 ${usedStr} (${pctStr})</div>`;
      } else {
        diskHtml = `<div>${freeStr} 可用</div><div style="font-size: 11px; color: var(--text-muted);">日志占用: ${usedStr}</div>`;
      }

      const lastHb = n.last_heartbeat ? new Date(n.last_heartbeat).toLocaleTimeString() : "-";
      const diskBadge = n.disk_device ? `<span style="font-size: 11px; color: var(--primary); display: block;">💾 ${this.escape(n.disk_device)} (${n.fs_type || 'ext4'})</span>` : '';
      const verBadge = n.version
        ? `<span class="badge" style="font-size: 10px; font-family: monospace; background: rgba(99, 102, 241, 0.2); color: #818cf8; border: 1px solid rgba(99, 102, 241, 0.35); margin-left: 6px;" title="节点运行版本">${this.escape(n.version)}</span>`
        : '';

      const sb = n.sandbox_status;
      const dockerCell = sb && sb.docker_available
        ? `<span class="badge ${sb.active_containers > 0 ? 'badge-primary' : 'badge-muted'}" title="${this.escape(sb.default_image || 'Docker 可用')}">🐳 ${sb.active_containers || 0}</span>`
        : `<span style="color: var(--text-dim); font-size: 11px;" title="${sb && sb.error ? this.escape(sb.error) : 'Docker 未上报或不可用'}">-</span>`;
      tr.innerHTML = `
        <td><strong>${this.escape(n.name)}</strong>${verBadge}${diskBadge}</td>
        <td><span class="badge ${n.role === "manager" ? "badge-info" : "badge-muted"}">${n.role}</span></td>
        <td><code>${this.escape(n.ip)}:${n.port}</code></td>
        <td>${statusBadge}</td>
        <td>${n.active_tasks || 0}</td>
        <td>${dockerCell}</td>
        <td>${memStr}</td>
        <td>${diskHtml}</td>
        <td class="col-priority-low">${lastHb}</td>
        <td>
          <div style="display: flex; gap: 4px; align-items: center; flex-wrap: wrap;">
            <button class="btn btn-secondary btn-sm" onclick="app.openNodeLogModal('${n.id}')" title="查看该节点实时运行日志与安装部署记录">📋 日志</button>
            ${n.role !== "manager" && this.currentUser?.role === "admin" ? `
              <button class="btn btn-sm ${isMaintenance ? 'btn-success' : 'btn-warning'}" onclick="app.toggleNodeMaintenance('${n.id}', ${!isMaintenance})" title="${isMaintenance ? '点击恢复正常上线' : '点击进入维护模式 (暂停新日志调度分配)'}">${isMaintenance ? '✅ 上线' : '🛠️ 维护'}</button>
              <button class="btn btn-danger btn-sm" onclick="app.openRemoveNodeModal('${n.id}')">移除</button>
            ` : (n.role === "manager" ? '<span style="color: var(--text-dim); font-size: 11px;">核心管理节点</span>' : '')}
          </div>
        </td>
      `;
      tbody.appendChild(tr);
    });
  },

  async toggleNodeMaintenance(nodeID, maintenance) {
    const actionName = maintenance ? "进入维护模式 (暂停分配新日志包)" : "恢复正常上线";
    const ok = await this.confirmModal({
      title: "节点维护模式变更",
      message: `确定要将节点【<strong style="color: #38bdf8;">${this.escape(nodeID)}</strong>】设为【${actionName}】吗？`,
      description: maintenance ? "进入维护模式后，系统调度器将暂时停止向该存储节点派发新日志包，现有存量日志检索不受影响。" : "恢复上线后，该节点将重新参与集群容量调度与日志均衡分发。",
      type: maintenance ? "warning" : "info",
      confirmText: "确认变更",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api("/api/nodes/maintenance", "POST", { node_id: nodeID, maintenance });
      if (!res.ok) {
        alert("操作失败: " + (await res.text()));
        return;
      }
      this.toastSuccess(`节点已成功设置为【${actionName}】！`);
      this.loadNodes();
    } catch (e) {
      alert("网络异常: " + e.message);
    }
  },

  async downloadDatabaseBackup() {
    const ok = await this.confirmModal({
      title: "导出数据库热快照",
      message: "确定要导出当前元数据库 (bbolt) 实时一致性热快照吗？",
      description: "系统将在线生成不中断读写的轻量事务一致性备份，并以 .db 数据库文件形式下载至本地。",
      type: "info",
      confirmText: "生成并下载",
      cancelText: "取消"
    });
    if (!ok) return;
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
    const toolbar = document.getElementById("deploy-disk-toolbar");
    if (toolbar) toolbar.style.display = "none";
    const searchInput = document.getElementById("deploy-disk-search");
    if (searchInput) searchInput.value = "";
    const badge = document.getElementById("deploy-disk-count-badge");
    if (badge) badge.innerText = "已选: 0 块";
    const listBox = document.getElementById("deploy-disk-list-box");
    if (listBox) {
      listBox.innerHTML = "";
      listBox.style.display = "none";
    }
    const hint = document.getElementById("deploy-disk-hint");
    if (hint) {
      hint.style.display = "none";
    }
    const portStatus = document.getElementById("deploy-port-status");
    if (portStatus) {
      portStatus.style.display = "none";
      portStatus.innerHTML = "";
    }
    this._lastDetectedDisks = [];
    this._portCheckTimer = null;
    this.openModal("modal-deploy");
  },

  // ================= 端口占用防呆探测与智能推荐 =================
  _portCheckTimer: null,
  _lastPortCheckAvailable: true,

  onDeployPortInput() {
    clearTimeout(this._portCheckTimer);
    this._portCheckTimer = setTimeout(() => {
      this.checkDeployPorts();
    }, 450);
  },

  async checkDeployPorts() {
    const host = document.getElementById("deploy-host")?.value.trim();
    const port = parseInt(document.getElementById("deploy-port")?.value, 10) || 22;
    const workerPortInput = document.getElementById("deploy-worker-port");
    const workerPort = parseInt(workerPortInput ? workerPortInput.value : "8081", 10);
    const username = document.getElementById("deploy-user")?.value.trim() || "root";
    const password = document.getElementById("deploy-pass")?.value || "";
    const statusEl = document.getElementById("deploy-port-status");
    const btnSubmit = document.getElementById("btn-deploy-submit");

    if (!workerPort || workerPort < 1024 || workerPort > 65535) {
      if (statusEl) {
        statusEl.style.display = "block";
        statusEl.style.color = "#ef4444";
        statusEl.innerHTML = "⚠️ 业务组件端口必须在 1024 ~ 65535 范围内！";
      }
      this._lastPortCheckAvailable = false;
      if (btnSubmit) btnSubmit.disabled = true;
      return;
    }

    if (!host) {
      if (statusEl) {
        statusEl.style.display = "block";
        statusEl.style.color = "var(--text-dim)";
        statusEl.innerHTML = "💡 填写目标主机 IP 后可自动检测端口是否被占用";
      }
      return;
    }

    // 计算待检测端口列表 (根据勾选的物理盘数量顺延递增)
    const diskInputVal = document.getElementById("deploy-disk-input")?.value.trim();
    const selectedDisks = diskInputVal ? diskInputVal.split(',').map(s => s.trim()).filter(Boolean) : [];
    const diskCount = Math.max(1, selectedDisks.length);

    const checkPorts = [];
    for (let i = 0; i < diskCount; i++) {
      checkPorts.push(workerPort + i);
    }

    if (statusEl) {
      statusEl.style.display = "block";
      statusEl.style.color = "var(--text-muted)";
      statusEl.innerHTML = `🔄 正在探测目标主机 ${host} 端口 [${checkPorts.join(", ")}] 占用状态...`;
    }

    try {
      const res = await this.api("/api/nodes/check-ports", "POST", {
        host,
        port,
        username,
        password,
        check_ports: checkPorts
      });

      if (!res.ok) {
        throw new Error(await res.text());
      }

      const result = await res.json();
      const portRangeStr = checkPorts.length > 1 ? `${checkPorts[0]} ~ ${checkPorts[checkPorts.length - 1]}` : `${checkPorts[0]}`;

      if (result.all_available) {
        this._lastPortCheckAvailable = true;
        if (btnSubmit) btnSubmit.disabled = false;
        if (statusEl) {
          statusEl.style.display = "block";
          statusEl.style.color = "#10b981";
          statusEl.innerHTML = `✔ 业务端口 <strong>${portRangeStr}</strong> (${checkPorts.length} 个实例) 全部空闲可用！无冲突`;
        }
        if (workerPortInput) {
          workerPortInput.style.borderColor = "#10b981";
        }
      } else {
        this._lastPortCheckAvailable = false;
        if (btnSubmit) btnSubmit.disabled = true;
        if (workerPortInput) {
          workerPortInput.style.borderColor = "#ef4444";
        }

        const conflictDescs = (result.conflicts || []).map(c => `<code>${c.port}</code>: ${c.reason}`).join("<br>");
        let recHtml = "";
        if (result.recommended_port && result.recommended_port > 0) {
          recHtml = ` <a href="javascript:void(0)" onclick="app.applyRecommendedPort(${result.recommended_port})" style="color: #38bdf8; text-decoration: underline; margin-left: 6px; font-weight: 600;">👉 一键应用推荐空闲端口 ${result.recommended_port}</a>`;
        }

        if (statusEl) {
          statusEl.style.display = "block";
          statusEl.style.color = "#ef4444";
          statusEl.innerHTML = `🚫 <strong>端口冲突不可用：</strong><br>${conflictDescs}<br>⚠️ 该端口已被占用，请更换端口！${recHtml}`;
        }
      }
    } catch (e) {
      // 探测异常时不阻断但提示警告
      if (statusEl) {
        statusEl.style.display = "block";
        statusEl.style.color = "#f59e0b";
        statusEl.innerHTML = `⚠️ 端口自动探测异常: ${e.message}，提交时将进行后置校验`;
      }
    }
  },

  applyRecommendedPort(port) {
    const input = document.getElementById("deploy-worker-port");
    if (input) {
      input.value = port;
      input.style.borderColor = "";
      this.checkDeployPorts();
    }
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
      const toolbar = document.getElementById("deploy-disk-toolbar");
      const searchInput = document.getElementById("deploy-disk-search");
      if (searchInput) searchInput.value = "";

      select.innerHTML = '<option value="">-- 请选择检测到的物理硬盘 (亦可上方多选) --</option>';

      if (!disks || disks.length === 0) {
        select.innerHTML = '<option value="">未检测到物理磁盘，请检查目标主机权限</option>';
        if (listBox) listBox.style.display = "none";
        if (toolbar) toolbar.style.display = "none";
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
          const searchKeywords = `${d.path} ${d.name || ''} ${d.size || ''} ${d.model || ''} ${d.status_text || ''}`.toLowerCase();
          
          if (isClean) {
            checkedDisks.push(d.path);
          }

          listHtml += `
            <label class="deploy-disk-item" data-disk-path="${d.path}" data-search="${searchKeywords}" data-is-system="${isSys}" style="display: flex; align-items: center; justify-content: space-between; padding: 6px 8px; margin-bottom: 4px; border-radius: 4px; background: ${isSys ? 'rgba(239, 68, 68, 0.1)' : (hasFS ? 'rgba(245, 158, 11, 0.08)' : 'rgba(255, 255, 255, 0.04)')}; cursor: ${isSys ? 'not-allowed' : 'pointer'};">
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
        if (toolbar) {
          toolbar.style.display = "flex";
        }

        this.updateDiskSelectionSummary();
      }
    } catch (e) {
      alert("探测目标主机磁盘失败: " + e.message);
    } finally {
      btn.disabled = false;
      btn.innerText = "🔍 探测目标磁盘";
    }
  },

  filterDetectedDisks() {
    const input = document.getElementById("deploy-disk-search");
    const query = input ? input.value.trim().toLowerCase() : "";
    const items = document.querySelectorAll("#deploy-disk-list-box .deploy-disk-item");
    let matchCount = 0;

    items.forEach(item => {
      const searchData = item.getAttribute("data-search") || "";
      if (!query || searchData.includes(query)) {
        item.style.display = "flex";
        matchCount++;
      } else {
        item.style.display = "none";
      }
    });

    const listBox = document.getElementById("deploy-disk-list-box");
    let emptyNotice = document.getElementById("deploy-disk-empty-search");
    if (matchCount === 0 && query) {
      if (!emptyNotice) {
        emptyNotice = document.createElement("div");
        emptyNotice.id = "deploy-disk-empty-search";
        emptyNotice.style.cssText = "font-size: 12px; color: var(--text-muted); text-align: center; padding: 12px;";
        emptyNotice.innerText = `未找到与 “${query}” 匹配的物理磁盘设备`;
        if (listBox) listBox.appendChild(emptyNotice);
      } else {
        emptyNotice.innerText = `未找到与 “${query}” 匹配的物理磁盘设备`;
        emptyNotice.style.display = "block";
      }
    } else if (emptyNotice) {
      emptyNotice.style.display = "none";
    }
  },

  selectAllDisks() {
    // 仅选中非系统盘 (未被 disabled 的项)
    const items = document.querySelectorAll("#deploy-disk-list-box .deploy-disk-item");
    items.forEach(item => {
      if (item.style.display !== "none") {
        const cb = item.querySelector('input[name="deploy_disk_cb"]:not([disabled])');
        if (cb) cb.checked = true;
      }
    });
    this.updateDiskSelectionSummary();
  },

  invertSelectDisks() {
    // 仅针对非系统盘进行反选
    const items = document.querySelectorAll("#deploy-disk-list-box .deploy-disk-item");
    items.forEach(item => {
      if (item.style.display !== "none") {
        const cb = item.querySelector('input[name="deploy_disk_cb"]:not([disabled])');
        if (cb) cb.checked = !cb.checked;
      }
    });
    this.updateDiskSelectionSummary();
  },

  clearSelectDisks() {
    const cbs = document.querySelectorAll('input[name="deploy_disk_cb"]:not([disabled])');
    cbs.forEach(cb => { cb.checked = false; });
    this.updateDiskSelectionSummary();
  },

  updateDiskSelectionSummary() {
    const allAvailable = document.querySelectorAll('input[name="deploy_disk_cb"]:not([disabled])');
    const checked = document.querySelectorAll('input[name="deploy_disk_cb"]:checked');
    const checkedVals = Array.from(checked).map(c => c.value);

    const diskInput = document.getElementById("deploy-disk-input");
    if (diskInput) diskInput.value = checkedVals.join(", ");

    const badge = document.getElementById("deploy-disk-count-badge");
    if (badge) {
      badge.innerText = `已选: ${checkedVals.length} / ${allAvailable.length} 块`;
    }

    const hint = document.getElementById("deploy-disk-hint");
    if (hint) {
      hint.style.display = "block";
      if (checkedVals.length > 0) {
        hint.style.background = "rgba(16, 185, 129, 0.15)";
        hint.style.border = "1px solid #10b981";
        hint.style.color = "#34d399";
        hint.innerHTML = `<strong>✅ 智能多盘部署已就绪：</strong>已勾选 ${checkedVals.length} 块独立物理盘 (<code>${checkedVals.join(", ")}</code>)。系统盘已被自动锁定，安装时将为勾选的各盘分别启动独立 Worker 进程。`;
      } else {
        hint.style.background = "rgba(239, 68, 68, 0.15)";
        hint.style.border = "1px solid #ef4444";
        hint.style.color = "#f87171";
        hint.innerHTML = `<strong>⚠️ 选盘提示：</strong>尚未选择任何独立数据盘！系统严禁使用系统盘存放日志，请通过上方列表勾选至少一块独立数据盘。`;
      }
    }

    // 选盘数量改变后，自动联动触发一次端口占用范围检测
    if (this._portCheckTimer) clearTimeout(this._portCheckTimer);
    this._portCheckTimer = setTimeout(() => {
      this.checkDeployPorts();
    }, 200);
  },

  onDiskCheckboxChange() {
    this.updateDiskSelectionSummary();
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
      
      // 同步勾选对应的 checkbox
      const cb = document.querySelector(`input[name="deploy_disk_cb"][value="${val}"]:not([disabled])`);
      if (cb) cb.checked = true;
      this.updateDiskSelectionSummary();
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

    // 强制校验：端口占用拦截防呆
    if (this._lastPortCheckAvailable === false) {
      alert(`【端口占用冲突】所填写的端口已被占用不可用！请查看端口输入框下方的冲突说明或更换端口。`);
      if (workerPortInput) workerPortInput.focus();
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
          if (workerPortInput) workerPortInput.focus();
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
      `[2/4] 正在建立 SSH 终端通道并实时流式推送安装包与执行磁盘格式化...\n`;
    btn.disabled = true;

    try {
      const token = localStorage.getItem("token") || "";
      const res = await fetch("/api/nodes/deploy", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Authorization": `Bearer ${token}`
        },
        body: JSON.stringify(payload)
      });

      if (!res.ok) {
        const err = await res.text();
        throw new Error(err);
      }

      // 实时流式读取服务端标准输出与执行诊断日志 (Transfer-Encoding: chunked)
      const reader = res.body.getReader();
      const decoder = new TextDecoder("utf-8");

      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        const text = decoder.decode(value, { stream: true });
        if (text) {
          term.innerText += text;
          term.scrollTop = term.scrollHeight;
        }
      }

      term.innerText += `\n[3/4] 远程执行完毕，正在刷新节点集群状态...\n`;
      setTimeout(() => this.loadNodes(), 2000);
      setTimeout(() => {
        term.innerText += `[4/4] 部署全部完成！请查看下方节点列表。\n`;
        btn.disabled = false;
        this.loadNodes();
      }, 4000);
    } catch (e) {
      term.innerText += `\n❌ 部署失败: ${e.message}\n`;
      btn.disabled = false;
    }
  },

  // ================= 单个节点日志实时查看 =================
  _currentNodeLogId: null,
  _currentNodeLogType: "service",

  async openNodeLogModal(nodeId) {
    const nodes = Array.isArray(this.nodes) ? this.nodes : [];
    const node = nodes.find(n => n && n.id === nodeId);
    if (!node) return;

    this._currentNodeLogId = nodeId;
    this._currentNodeLogType = "service";

    const titleEl = document.getElementById("node-log-modal-title");
    const badgeEl = document.getElementById("node-log-status-badge");
    const hintEl = document.getElementById("node-log-info-hint");
    const term = document.getElementById("node-log-terminal");

    const diskStr = node.disk_device ? ` | 💾 ${node.disk_device}` : '';
    if (titleEl) titleEl.innerText = `📋 节点日志 - ${node.name} (${node.ip}:${node.port}${diskStr})`;
    if (badgeEl) {
      const isOnline = node.status === "online";
      badgeEl.className = isOnline ? "badge badge-success" : (node.status === "disk_waiting" ? "badge badge-warning" : "badge badge-danger");
      badgeEl.innerText = isOnline ? "在线" : (node.status === "disk_waiting" ? "磁盘未就绪" : "离线");
    }
    if (hintEl) hintEl.innerText = `角色: ${node.role} | 路径: ${node.mount_point || '-'}`;

    this.updateNodeLogTabButtons();
    term.innerText = "正在拉取节点日志，请稍候...";
    this.openModal("modal-node-log");

    await this.fetchCurrentNodeLogs();
  },

  updateNodeLogTabButtons() {
    const btnSvc = document.getElementById("btn-node-log-service");
    const btnIns = document.getElementById("btn-node-log-install");
    if (btnSvc && btnIns) {
      if (this._currentNodeLogType === "service") {
        btnSvc.className = "btn btn-sm btn-primary";
        btnIns.className = "btn btn-sm btn-secondary";
      } else {
        btnSvc.className = "btn btn-sm btn-secondary";
        btnIns.className = "btn btn-sm btn-primary";
      }
    }
  },

  async switchNodeLogType(type) {
    if (this._currentNodeLogType === type) return;
    this._currentNodeLogType = type;
    this.updateNodeLogTabButtons();
    await this.fetchCurrentNodeLogs();
  },

  async fetchCurrentNodeLogs() {
    if (!this._currentNodeLogId) return;
    const term = document.getElementById("node-log-terminal");
    term.innerText = `正在加载【${this._currentNodeLogType === 'service' ? '服务运行日志' : '部署安装日志'}】...`;

    try {
      const res = await this.api(`/api/nodes/${encodeURIComponent(this._currentNodeLogId)}/logs?type=${this._currentNodeLogType}&lines=200`);
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const logText = await res.text();
      term.innerText = logText || "(暂无日志输出)";
      const hintEl = document.getElementById("node-log-info-hint");
      if (logText && logText.includes("无法连接业务节点")) {
        term.scrollTop = 0;
        if (hintEl) {
          hintEl.innerHTML = `<span style="color: #f87171; font-weight: 500;">⚠️ 节点端口直连受阻</span> <a href="javascript:void(0)" onclick="app.switchNodeLogType('install')" style="color: #38bdf8; text-decoration: underline; margin-left: 4px;">切换至安装日志</a>`;
        }
      } else {
        term.scrollTop = term.scrollHeight;
      }
    } catch (e) {
      term.innerText = `❌ 获取日志失败: ${e.message}`;
    }
  },

  refreshCurrentNodeLogs() {
    return this.fetchCurrentNodeLogs();
  },

  copyCurrentNodeLogs() {
    const term = document.getElementById("node-log-terminal");
    if (!term || !term.innerText) return;
    this.copyToClipboard(term.innerText).then(ok => {
      if (ok) {
        if (typeof this.toastSuccess === 'function') {
          this.toastSuccess("✔ 日志已复制到剪贴板");
        } else {
          alert("✔ 日志已复制到剪贴板");
        }
      }
    });
  },

  downloadCurrentNodeLogs() {
    const term = document.getElementById("node-log-terminal");
    if (!term || !term.innerText) return;
    const blob = new Blob([term.innerText], { type: "text/plain;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `${this._currentNodeLogId || 'worker'}_${this._currentNodeLogType}_${new Date().toISOString().slice(0,10)}.log`;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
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
    const el = document.getElementById("agent-script-cmd");
    const text = el ? (el.value || el.innerText) : "";
    if (!text) return;
    this.copyToClipboard(text).then(ok => {
      if (ok) {
        if (typeof this.toastSuccess === 'function') {
          this.toastSuccess("离线一键安装接入命令已复制到剪贴板！可在远程机器终端粘贴运行。");
        } else {
          alert("离线一键安装接入命令已复制到剪贴板！可在远程机器终端粘贴运行。");
        }
      }
    });
  },

  // ================= 用户与存储空间 =================

  async loadUsers() {
    try {
      await this.loadPermissionDefinitions();
      const res = await this.api("/api/users");
      if (res.ok) {
        this.users = await res.json();
        this.renderUsers();
      }
    } catch (e) {
      console.error(e);
    }
    // 同步加载自动化脚本 API Token 凭证列表
    this.loadAPITokens();
  },

  renderUsers() {
    const tbody = document.querySelector("#table-users tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    this.users.forEach(u => {
      const tr = document.createElement("tr");
      tr.className = "expandable-row";
      tr.id = `user-row-${u.username}`;
      tr.title = "点击整行可展开/收起用户详细配额与权限明细";
      tr.onclick = (e) => {
        if (e.target.closest("button, a, input, select, .dropdown-menu, .badge[onclick]")) return;
        this.toggleUserDrawer(u.username);
      };

      const usedMB = (u.used_storage_bytes / (1024 * 1024)).toFixed(1);
      const quotaMB = u.space_quota_bytes > 0 ? (u.space_quota_bytes / (1024 * 1024)).toFixed(0) : "不限";
      let percent = 0;
      if (u.space_quota_bytes > 0) {
        percent = Math.min(100, Math.round((u.used_storage_bytes / u.space_quota_bytes) * 100));
      }

      const displayName = u.display_name ? this.escape(u.display_name) : '';
      const remark = u.remark ? this.escape(u.remark) : '<span style="color: var(--text-dim);">-</span>';
      const statusBadge = u.status === "disabled"
        ? '<span class="badge badge-danger">已禁用</span>'
        : '<span class="badge badge-success">正常启用</span>';

      const permLabels = {
        "rule:view": { label: "查规则", color: "rgba(16, 185, 129, 0.2)", textColor: "#34d399", border: "rgba(16, 185, 129, 0.4)" },
        "rule:add": { label: "加规则", color: "rgba(59, 130, 246, 0.2)", textColor: "#60a5fa", border: "rgba(59, 130, 246, 0.4)" },
        "rule:edit": { label: "改规则", color: "rgba(245, 158, 11, 0.2)", textColor: "#fbbf24", border: "rgba(245, 158, 11, 0.4)" },
        "rule:delete": { label: "删规则", color: "rgba(239, 68, 68, 0.2)", textColor: "#f87171", border: "rgba(239, 68, 68, 0.4)" },
        "rule:import": { label: "导规则", color: "rgba(168, 85, 247, 0.2)", textColor: "#c084fc", border: "rgba(168, 85, 247, 0.4)" },
        "rule:export": { label: "出规则", color: "rgba(14, 165, 233, 0.2)", textColor: "#38bdf8", border: "rgba(14, 165, 233, 0.4)" },
        "archive:view": { label: "看日志", color: "rgba(148, 163, 184, 0.2)", textColor: "#cbd5e1", border: "rgba(148, 163, 184, 0.4)" },
        "archive:upload": { label: "传日志", color: "rgba(148, 163, 184, 0.2)", textColor: "#cbd5e1", border: "rgba(148, 163, 184, 0.4)" },
        "archive:delete": { label: "删日志", color: "rgba(148, 163, 184, 0.2)", textColor: "#cbd5e1", border: "rgba(148, 163, 184, 0.4)" },
        "search:query": { label: "搜日志", color: "rgba(148, 163, 184, 0.2)", textColor: "#cbd5e1", border: "rgba(148, 163, 184, 0.4)" },
        "diff:view": { label: "差分", color: "rgba(148, 163, 184, 0.2)", textColor: "#cbd5e1", border: "rgba(148, 163, 184, 0.4)" },
      };

      const perms = u.permissions || [];
      let permChips = "";
      if (u.role === "admin") {
        permChips = '<span class="badge badge-primary" style="font-size: 10.5px;">🛡️ 全量权限</span>';
      } else if (perms.length === 0) {
        permChips = '<span style="color: var(--text-dim); font-size: 11px;">无特殊权限</span>';
      } else {
        permChips = perms.map(p => {
          const item = permLabels[p] || { label: p, color: "rgba(100, 116, 139, 0.2)", textColor: "#94a3b8", border: "rgba(100, 116, 139, 0.4)" };
          return `<span style="display: inline-block; padding: 1px 5px; font-size: 10px; border-radius: 3px; background: ${item.color}; color: ${item.textColor}; border: 1px solid ${item.border};" title="${this.escape(p)}">${this.escape(item.label)}</span>`;
        }).join("");
      }

      tr.innerHTML = `
        <td>
          <div style="display: flex; align-items: center; min-width: 140px;">
            <span class="expand-trigger-btn" id="expand-icon-user-${this.escape(u.username)}" title="点击展开/收起用户详细配额与权限明细">▶</span>
            <div>
              <strong>${this.escape(u.username)}</strong>
              ${displayName ? `<div style="font-size: 11px; color: var(--text-muted);">${displayName}</div>` : ''}
            </div>
          </div>
        </td>
        <td><span class="badge ${u.role === "admin" ? "badge-info" : "badge-muted"}">${u.role === "admin" ? "管理员" : "普通用户"}</span></td>
        <td>
          <div style="min-width: 160px;">
            <div style="display: flex; justify-content: space-between; font-size: 11px; margin-bottom: 2px;">
              <span><strong>${usedMB} MB</strong> / ${quotaMB === "不限" ? "不限" : quotaMB + " MB"}</span>
              <span style="color: ${percent > 85 ? 'var(--danger)' : 'var(--text-muted)'}; font-weight: 600;">${percent}%</span>
            </div>
            <div style="height: 5px; background: #334155; border-radius: 3px; overflow: hidden;">
              <div style="width: ${percent}%; height: 100%; background: ${percent > 85 ? "var(--danger)" : "var(--primary)"};"></div>
            </div>
          </div>
        </td>
        <td class="col-priority-low">
          <div style="display: flex; gap: 4px; flex-wrap: wrap; max-width: 220px;">
            ${permChips}
          </div>
        </td>
        <td>${statusBadge}</td>
        <td style="white-space: nowrap; text-align: right;">
          <div style="display: inline-flex; gap: 5px; align-items: center; justify-content: flex-end;">
            <button class="btn btn-secondary btn-xs" onclick="app.openEditUserModal('${this.escape(u.username)}')" title="编辑该用户的角色、状态、配额及基本信息">✏️ 编辑</button>
            <button class="btn btn-secondary btn-xs" onclick="app.openChangePasswordModal('${this.escape(u.username)}')" title="修改该账号的登录密码">🔑 改密</button>
            ${u.username !== "admin" ? `
              <button class="btn btn-danger btn-xs" onclick="app.deleteUser('${this.escape(u.username)}')">删除</button>
            ` : '<span style="color: var(--text-dim); font-size: 11px;">默认管理员</span>'}
          </div>
        </td>
      `;
      tbody.appendChild(tr);

      // 渐进式详情抽屉行
      const drawerTr = document.createElement("tr");
      drawerTr.className = "row-detail-drawer";
      drawerTr.id = `user-drawer-${u.username}`;
      drawerTr.style.display = "none";
      drawerTr.innerHTML = `
        <td colspan="6">
          <div class="drawer-content-box">
            <div class="drawer-grid">
              <div>
                <h6 style="color: #38bdf8; font-size: 12px; margin: 0 0 6px 0; font-weight: 600;">🛡️ 细分功能权限明细</h6>
                <div style="display: flex; gap: 5px; flex-wrap: wrap; background: rgba(0,0,0,0.25); padding: 8px 12px; border-radius: 4px; border: 1px solid rgba(255,255,255,0.06);">
                  ${permChips}
                </div>
                <div style="margin-top: 8px; font-size: 11px; color: var(--text-muted);">
                  <span>💬 备注说明: ${remark}</span>
                </div>
              </div>
              <div>
                <h6 style="color: #4ade80; font-size: 12px; margin: 0 0 6px 0; font-weight: 600;">💾 存储配额与账号属性</h6>
                <div style="background: rgba(0,0,0,0.25); padding: 8px 12px; border-radius: 4px; border: 1px solid rgba(255,255,255,0.06); font-size: 11.5px; color: var(--text-secondary); line-height: 1.6;">
                  <div>空间限额: <strong>${quotaMB === "不限" ? "无上限 (不限)" : quotaMB + " MB"}</strong> · 实际占用: <strong>${usedMB} MB (${percent}%)</strong></div>
                  <div>创建日期: <strong>${new Date(u.created_at).toLocaleString()}</strong></div>
                  <div>专属存储目录: <code>/data/users/${this.escape(u.username)}/</code></div>
                </div>
              </div>
            </div>
          </div>
        </td>
      `;
      tbody.appendChild(drawerTr);
    });
  },

  toggleUserDrawer(username) {
    const drawer = document.getElementById(`user-drawer-${username}`);
    const icon = document.getElementById(`expand-icon-user-${username}`);
    const row = document.getElementById(`user-row-${username}`);
    if (!drawer) return;
    const isHidden = drawer.style.display === "none";
    drawer.style.display = isHidden ? "table-row" : "none";
    if (row) row.classList.toggle("expanded", isHidden);
    if (icon) icon.textContent = isHidden ? "▼" : "▶";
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
      if (typeof this.toastSuccess === "function") {
        this.toastSuccess(data.message || "密码修改成功！");
      } else if (typeof this.showToast === "function") {
        this.showToast(data.message || "密码修改成功！", "success");
      } else {
        alert(data.message || "密码修改成功！");
      }
    } catch (e) {
      alert("修改密码失败: " + e.message);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "确认修改密码";
      }
    }
  },

  async loadPermissionDefinitions() {
    const response = await this.api("/api/permissions");
    if (!response.ok) throw new Error("权限列表读取失败");
    this.permissionDefs = (await response.json()).map(item => ({...item, desc: item.description}));
  },

  permissionDefs: [
    { key: "rule:view", label: "查询规则", group: "故障规则权限", desc: "查看规则列表与详情" },
    { key: "rule:add", label: "增加规则", group: "故障规则权限", desc: "添加自定义故障特征规则" },
    { key: "rule:edit", label: "修改规则", group: "故障规则权限", desc: "编辑规则、启用/禁用及规则升级" },
    { key: "rule:delete", label: "删除规则", group: "故障规则权限", desc: "删除系统中的故障特征规则" },
    { key: "rule:import", label: "导入规则", group: "故障规则权限", desc: "批量导入规则文件 (JSON/CSV)" },
    { key: "rule:export", label: "导出规则", group: "故障规则权限", desc: "导出系统规则为文件" },
    { key: "archive:view", label: "浏览日志", group: "日志分析权限", desc: "在线浏览与解包日志归档 (默认开启，可查看包括他人上传的所有日志)" },
    { key: "archive:upload", label: "上传日志", group: "日志分析权限", desc: "上传日志压缩包进行诊断 (默认开启)" },
    { key: "archive:delete", label: "删除他人日志", group: "日志分析权限", desc: "删除其他成员上传的日志 (用户对自己上传的日志默认拥有删除权限)" },
    { key: "search:query", label: "全局检索", group: "日志分析权限", desc: "跨日志全文多维度搜索" },
    { key: "diff:view", label: "基准差分", group: "日志分析权限", desc: "执行基准包与故障包差分对比" },
    { key: "archive:copilot", label: "归档 Copilot 按钮", group: "日志分析权限", desc: "在日志归档列表中显示并使用 🤖 Copilot 操作按钮 (受系统全局开关管控)" },
    { key: "user:export", label: "导出用户备份", group: "系统管理权限", desc: "导出全量用户配置备份 (供自动化运维与灾备对接)" }
  ],

  renderPermissionCheckboxes(modalType, userPerms = []) {
    const container = document.getElementById(`${modalType}-perms-wrapper`) ||
                      document.getElementById(`${modalType}-user-perms-wrapper`);
    if (!container) return;
    const currentSet = new Set(userPerms);

    const groups = {};
    this.permissionDefs.forEach(p => {
      if (!groups[p.group]) groups[p.group] = [];
      groups[p.group].push(p);
    });

    let html = '';
    for (const [groupName, items] of Object.entries(groups)) {
      html += `
        <div style="margin-bottom: 10px;">
          <div style="font-size: 12px; font-weight: 600; color: var(--primary); margin-bottom: 6px;">${groupName}</div>
          <div style="display: grid; grid-template-columns: repeat(auto-fill, minmax(160px, 1fr)); gap: 8px;">
      `;
      items.forEach(item => {
        const defaultView = modalType !== 'token' && ['rule:view', 'noise:view'].includes(item.key);
        const checked = currentSet.has(item.key) || defaultView ? 'checked' : '';
        html += `
          <label style="display: flex; align-items: center; gap: 6px; font-size: 12px; color: var(--text-normal); margin-bottom: 0; cursor: pointer; user-select: none;" title="${this.escape(item.desc)}">
            <input type="checkbox" class="${modalType}-perm-checkbox" value="${item.key}" ${checked} ${defaultView ? 'disabled data-default-view="true"' : ''}>
            <span>${this.escape(item.label)}</span>
          </label>
        `;
      });
      html += `
          </div>
        </div>
      `;
    }
    container.innerHTML = html;
  },

  setPermCheckboxes(modalType, mode) {
    const checkboxes = document.querySelectorAll(`.${modalType}-perm-checkbox`);
    checkboxes.forEach(cb => {
      if (cb.dataset.defaultView) { cb.checked = true; return; }
      if (mode === 'all') {
        cb.checked = true;
      } else if (mode === 'none') {
        cb.checked = false;
      } else if (mode === 'rules_all') {
        cb.checked = cb.value.startsWith('rule:');
      } else if (mode === 'default') {
        cb.checked = ['archive:view', 'archive:upload', 'search:query', 'diff:view', 'archive:copilot'].includes(cb.value);
      }
    });
  },

  onUserRoleChange(modalType) {
    const roleSelect = document.getElementById(`${modalType}-user-role-select`) ||
                       document.getElementById(`${modalType}-role-select`) ||
                       document.getElementById(`user-role-select`);
    const role = roleSelect ? roleSelect.value : 'user';
    const hint = document.getElementById(`${modalType}-perms-admin-hint`) ||
                 document.getElementById(`${modalType}-user-perms-admin-hint`);
    const wrapper = document.getElementById(`${modalType}-perms-wrapper`) ||
                    document.getElementById(`${modalType}-user-perms-wrapper`);
    const quickBtns = document.getElementById(`${modalType}-perm-quick-btns`) ||
                      document.getElementById(`${modalType}-user-perm-quick-btns`);

    if (role === 'admin') {
      if (hint) hint.style.display = 'block';
      if (wrapper) {
        wrapper.style.opacity = '0.5';
        wrapper.style.pointerEvents = 'none';
      }
      if (quickBtns) quickBtns.style.display = 'none';
      const checkboxes = document.querySelectorAll(`.${modalType}-perm-checkbox`);
      checkboxes.forEach(cb => { cb.checked = true; cb.disabled = true; });
    } else {
      if (hint) hint.style.display = 'none';
      if (wrapper) {
        wrapper.style.opacity = '1';
        wrapper.style.pointerEvents = 'auto';
      }
      if (quickBtns) quickBtns.style.display = 'flex';
      const checkboxes = document.querySelectorAll(`.${modalType}-perm-checkbox`);
      checkboxes.forEach(cb => { cb.disabled = Boolean(cb.dataset.defaultView); if (cb.dataset.defaultView) cb.checked = true; });
    }
  },

  collectSelectedPermissions(modalType) {
    const roleSelect = document.getElementById(`${modalType}-user-role-select`) ||
                       document.getElementById(`${modalType}-role-select`) ||
                       document.getElementById(`user-role-select`);
    if (roleSelect && roleSelect.value === 'admin') {
      return [];
    }
    const checkboxes = document.querySelectorAll(`.${modalType}-perm-checkbox:checked`);
    return Array.from(checkboxes).map(cb => cb.value);
  },

  openCreateUserModal() {
    document.getElementById("user-username").value = "";
    document.getElementById("user-password").value = "";
    const dnameEl = document.getElementById("user-displayname");
    if (dnameEl) dnameEl.value = "";
    const emailEl = document.getElementById("user-email");
    if (emailEl) emailEl.value = "";
    const importInput = document.getElementById("input-modal-user-import");
    if (importInput) importInput.value = "";

    const roleSelect = document.getElementById("user-role-select");
    if (roleSelect) roleSelect.value = "user";
    this.renderPermissionCheckboxes('user', ['archive:view', 'archive:upload', 'search:query', 'diff:view', 'archive:copilot']);
    this.onUserRoleChange('user');
    this.openModal("modal-user");
  },

  downloadUserJsonTemplate() {
    const template = [
      {
        "username": "developer1",
        "password": "Password123!",
        "role": "user",
        "space_quota_bytes": 10737418240,
        "status": "active",
        "display_name": "研发工程师",
        "email": "dev1@example.com",
        "remark": "存储研发团队",
        "permissions": [
          "archive:view",
          "archive:upload",
          "search:query",
          "diff:view",
          "archive:copilot"
        ]
      },
      {
        "username": "auditor1",
        "password": "Password123!",
        "role": "user",
        "space_quota_bytes": 5368709120,
        "status": "active",
        "display_name": "审计专员",
        "email": "auditor1@example.com",
        "remark": "安全合规审计",
        "permissions": [
          "archive:view",
          "audit:view",
          "audit:export"
        ]
      }
    ];
    const blob = new Blob([JSON.stringify(template, null, 2)], { type: "application/json;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "users_template.json";
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
  },

  async handleModalUserImport(event) {
    const file = event.target.files && event.target.files[0];
    if (!file) return;

    try {
      const text = await file.text();
      let data = JSON.parse(text);
      let users = [];
      if (Array.isArray(data)) {
        users = data;
      } else if (data && Array.isArray(data.users)) {
        users = data.users;
      } else if (data && typeof data === 'object' && (data.username || data.Password || data.Username)) {
        users = [data];
      }

      if (users.length === 0) {
        alert("JSON 文件中未发现有效用户数据配置！");
        return;
      }

      if (users.length > 1) {
        const ok = await this.confirmModal({
          title: "批量导入用户确认",
          message: `检测到该 JSON 文件包含 <strong style="color: #38bdf8;">${users.length}</strong> 名用户的配置，是否直接批量导入系统？`,
          description: "选择「确认批量导入」将直接导入全量用户；选择「取消」将仅取首位用户填充当前表单。",
          type: "info",
          confirmText: "确认批量导入",
          cancelText: "仅填充首位用户"
        });

        if (ok) {
          await this.executeUserImport(file, users);
          this.closeModal("modal-user");
          return;
        }
      }

      // 填充表单首位用户
      const u = users[0];
      const uname = u.username || u.Username || "";
      const pwd = u.password || u.Password || "";
      const role = (u.role || u.Role || "user").toLowerCase();
      const quota = u.space_quota_bytes !== undefined ? u.space_quota_bytes : (u.SpaceQuotaBytes !== undefined ? u.SpaceQuotaBytes : 0);
      const dname = u.display_name || u.DisplayName || "";
      const email = u.email || u.Email || "";
      const perms = u.permissions || u.Permissions || null;

      document.getElementById("user-username").value = uname;
      document.getElementById("user-password").value = pwd;
      const dnameEl = document.getElementById("user-displayname");
      if (dnameEl) dnameEl.value = dname;
      const emailEl = document.getElementById("user-email");
      if (emailEl) emailEl.value = email;

      const roleSelect = document.getElementById("user-role-select");
      if (roleSelect) {
        roleSelect.value = role === "admin" ? "admin" : "user";
      }

      const quotaSelect = document.getElementById("user-quota-select");
      if (quotaSelect) {
        let matched = false;
        for (let i = 0; i < quotaSelect.options.length; i++) {
          const opt = quotaSelect.options[i];
          if (parseInt(opt.value, 10) === parseInt(quota, 10)) {
            quotaSelect.value = opt.value;
            matched = true;
            break;
          }
        }
        if (!matched) {
          const newOpt = document.createElement("option");
          newOpt.value = quota;
          const mb = (quota / (1024 * 1024)).toFixed(0);
          newOpt.text = `${mb} MB (自定义)`;
          quotaSelect.appendChild(newOpt);
          quotaSelect.value = quota;
        }
      }

      // 细分权限复选框
      if (Array.isArray(perms)) {
        this.renderPermissionCheckboxes('user', perms);
      } else {
        this.renderPermissionCheckboxes('user', ['archive:view', 'archive:upload', 'search:query', 'diff:view', 'archive:copilot']);
      }
      this.onUserRoleChange('user');

      if (typeof this.toastSuccess === 'function') {
        this.toastSuccess(`已从 JSON 文件读取用户【${uname || '未命名'}】的配置并自动填入表单！`);
      } else {
        alert(`✔ 已从 JSON 文件读取用户【${uname || '未命名'}】的配置并自动填入表单！`);
      }
    } catch (err) {
      alert("解析用户 JSON 文件失败: " + err.message);
    } finally {
      event.target.value = "";
    }
  },

  triggerImportUsers() {
    const input = document.getElementById("input-import-users-file");
    if (input) {
      input.value = "";
      input.click();
    }
  },

  async handleImportUsersFile(event) {
    const file = event.target.files && event.target.files[0];
    if (!file) return;

    const ok = await this.confirmModal({
      title: "批量导入用户 (JSON)",
      message: `确定要从文件【<strong style="color: #38bdf8;">${this.escape(file.name)}</strong>】导入系统用户吗？`,
      description: "同名用户将自动更新角色、配额与权限，新用户将自动创建分配主目录。",
      type: "info",
      confirmText: "确认导入",
      cancelText: "取消"
    });
    if (!ok) {
      event.target.value = "";
      return;
    }

    try {
      await this.executeUserImport(file);
    } finally {
      event.target.value = "";
    }
  },

  openExportUsersModal() {
    const scopeFull = document.getElementById("export-scope-full");
    if (scopeFull) scopeFull.checked = true;
    const encRadio = document.getElementById("export-user-mode-enc");
    if (encRadio) encRadio.checked = true;
    this.onExportUserModeChange('encrypted');
    const p1 = document.getElementById("export-user-password");
    if (p1) p1.value = "";
    const p2 = document.getElementById("export-user-password-confirm");
    if (p2) p2.value = "";
    this.openModal("modal-export-users");
  },

  onExportUserModeChange(mode) {
    const group = document.getElementById("export-user-pwd-group");
    if (group) {
      group.style.display = (mode === 'encrypted') ? 'block' : 'none';
    }
  },

  async submitExportUsers() {
    const scopeEl = document.querySelector('input[name="export-config-scope"]:checked');
    const scope = scopeEl ? scopeEl.value : 'full';
    const modeEl = document.querySelector('input[name="export-user-mode"]:checked');
    const mode = modeEl ? modeEl.value : 'encrypted';
    let password = "";
    if (mode === 'encrypted') {
      const p1El = document.getElementById("export-user-password");
      const p2El = document.getElementById("export-user-password-confirm");
      password = p1El ? p1El.value : "";
      const confirmPwd = p2El ? p2El.value : "";
      if (password.length < 6) {
        alert("备份加密口令长度不得少于 6 位！");
        return;
      }
      if (password !== confirmPwd) {
        alert("两次输入的加密口令不一致，请重新输入！");
        return;
      }
    }

    const btn = document.getElementById("btn-submit-export-users");
    const originText = btn ? btn.innerHTML : "";
    if (btn) {
      btn.disabled = true;
      btn.innerHTML = `⏳ 正在打包导出...`;
    }

    try {
      const token = localStorage.getItem("session_token") || sessionStorage.getItem("session_token") || "";
      const res = await fetch(`/api/system/config/export?token=${encodeURIComponent(token)}`, {
        method: "POST",
        headers: {
          "Content-Type": "application/json"
        },
        body: JSON.stringify({ mode: mode, scope: scope, password: password })
      });

      if (!res.ok) {
        const errText = await res.text();
        throw new Error(errText || "导出备份失败");
      }

      let filename = `${scope === 'full' ? 'config' : 'users'}-backup-${mode}-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-")}.json`;
      const disposition = res.headers.get("Content-Disposition");
      if (disposition && disposition.indexOf("filename=") !== -1) {
        const match = disposition.match(/filename="?([^";]+)"?/);
        if (match && match[1]) {
          filename = match[1];
        }
      }

      const blob = await res.blob();
      const downloadUrl = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = downloadUrl;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      URL.revokeObjectURL(downloadUrl);

      this.closeModal("modal-export-users");
      const scopeDesc = scope === 'full' ? '全量系统非默认配置' : '用户配置';
      if (typeof this.toastSuccess === 'function') {
        this.toastSuccess(`${scopeDesc}备份文件【${filename}】已成功生成并开始下载！`);
      } else {
        alert(`✔ ${scopeDesc}备份文件【${filename}】已成功生成并开始下载！`);
      }
    } catch (err) {
      alert("导出配置备份失败: " + err.message);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.innerHTML = originText;
      }
    }
  },

  async executeUserImport(file, parsedData, password) {
    let res;
    if (file instanceof File) {
      const formData = new FormData();
      formData.append("file", file);
      if (password) {
        formData.append("password", password);
      }
      res = await this.api("/api/users/import", "POST", formData);
    } else {
      let payload = parsedData || file;
      if (password && typeof payload === 'object' && !Array.isArray(payload)) {
        payload.backup_password = password;
      }
      res = await this.api("/api/users/import", "POST", payload);
    }

    if (!res.ok) {
      const err = await res.text();
      let jsonErr = null;
      try {
        jsonErr = JSON.parse(err);
      } catch (e) {
        // 非 JSON 格式错误直接抛出
      }

      if (jsonErr && jsonErr.need_password) {
        const pwd = typeof this.promptModal === "function"
          ? await this.promptModal({
              title: "备份包口令解密",
              message: "检测到该文件为口令加密备份包，请输入解密口令：",
              placeholder: "请输入备份包解密密码",
              isPassword: true,
              confirmText: "解密并导入"
            })
          : (typeof prompt === "function" ? prompt("检测到该文件为口令加密备份包，请输入解密口令：") : "");
        if (pwd) {
          return await this.executeUserImport(file, parsedData, pwd);
        }
        return;
      }
      throw new Error(err);
    }
    const data = await res.json();
    const msg = data.message || `用户导入成功：新增 ${data.created || 0} 个，更新 ${data.updated || 0} 个`;
    if (data.errors && data.errors.length > 0) {
      const errList = data.errors.map(e => `• ${this.escape ? this.escape(e) : e}`).join('<br>');
      if (typeof this.alertModal === "function") {
        await this.alertModal({
          title: "用户导入部分完成",
          message: msg,
          desc: `<div style="max-height: 180px; overflow-y: auto; line-height: 1.6;"><strong>⚠️ 注意事项 / 导入错误：</strong><br>${errList}</div>`,
          type: "warning"
        });
      } else if (typeof alert === "function") {
        alert(`${msg}\n\n⚠️ 注意：\n${data.errors.join('\n')}`);
      }
    } else if (typeof this.toastSuccess === 'function') {
      this.toastSuccess(msg);
    } else {
      if (typeof this.toast === "function") {
        this.toast(msg, "success");
      } else if (typeof alert === "function") {
        alert("✔ " + msg);
      }
    }
    this.loadUsers();
    if (data.summary) {
      if (typeof this.loadRules === 'function') this.loadRules();
      if (typeof this.loadTools === 'function') this.loadTools();
      if (typeof this.loadAPITokens === 'function') this.loadAPITokens();
      if (typeof this.loadPreprocessRules === 'function') this.loadPreprocessRules();
    }
  },

  async submitUser() {
    const u = document.getElementById("user-username").value.trim();
    const p = document.getElementById("user-password").value;
    const r = document.getElementById("user-role-select").value;
    const q = parseInt(document.getElementById("user-quota-select").value, 10);
    const perms = this.collectSelectedPermissions('user');
    const dnameEl = document.getElementById("user-displayname");
    const dname = dnameEl ? dnameEl.value.trim() : "";
    const emailEl = document.getElementById("user-email");
    const email = emailEl ? emailEl.value.trim() : "";

    try {
      const res = await this.api("/api/users", "POST", {
        username: u,
        password: p,
        role: r,
        space_quota_bytes: q,
        permissions: perms,
        display_name: dname,
        email: email,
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
    const ok = await this.confirmModal({
      title: "删除用户账号",
      message: `确定要彻底删除用户【<strong style="color: #f87171;">${this.escape(username)}</strong>】吗？`,
      description: "⚠️ 警告：删除该用户将同时级联清理其上传的所有历史日志包和会话数据，操作不可撤回！",
      type: "danger",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    await this.api(`/api/users/${username}`, "DELETE");
    this.toastSuccess(`用户【${username}】已彻底删除！`);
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

    // 权限列表渲染与回填
    this.renderPermissionCheckboxes('edit', user.permissions || []);
    this.onUserRoleChange('edit');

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
    const perms = this.collectSelectedPermissions('edit');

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
        permissions: perms,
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

  // ================= 自动化脚本 API Token 凭证管理 =================

  async loadAPITokens() {
    try {
      await this.loadPermissionDefinitions();
      const res = await this.api("/api/tokens");
      if (res.ok) {
        this.apiTokens = await res.json();
        this.renderAPITokens();
      }
    } catch (e) {
      console.error("加载 API Token 列表失败:", e);
    }
  },

  renderAPITokens() {
    const tbody = document.querySelector("#table-api-tokens tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    if (!this.apiTokens || this.apiTokens.length === 0) {
      const emptyTr = document.createElement("tr");
      emptyTr.innerHTML = `
        <td colspan="9" style="text-align: center; color: var(--text-muted); padding: 24px; font-size: 13px;">
          暂无自动化 API Token 凭证。点击右上角【➕ 创建自动化 Token】可为 CI/CD 流水线或自动化脚本生成独立凭证。
        </td>
      `;
      tbody.appendChild(emptyTr);
      return;
    }

    const permLabelMap = {};
    if (Array.isArray(this.permissionDefs)) {
      this.permissionDefs.forEach(p => { permLabelMap[p.key] = p.label; });
    }

    this.apiTokens.forEach(tok => {
      const tr = document.createElement("tr");
      const quotaStr = tok.space_quota_bytes > 0
        ? (tok.space_quota_bytes / (1024 * 1024)).toFixed(0) + " MB"
        : '<span style="color: var(--text-muted);">不限</span>';

      // 权限标签徽章
      let permsHtml = '';
      if (tok.permissions && tok.permissions.includes('*')) {
        permsHtml = '<span class="badge" style="background: rgba(239, 68, 68, 0.15); color: #f87171; border: 1px solid rgba(239, 68, 68, 0.3);">全量权限 (*)</span>';
      } else if (tok.permissions && tok.permissions.length > 0) {
        const displayed = tok.permissions.slice(0, 3).map(p => {
          const lbl = permLabelMap[p] || p;
          return `<span class="badge badge-info" style="font-size: 11px; margin-right: 4px;">${this.escape(lbl)}</span>`;
        }).join('');
        const moreCount = tok.permissions.length - 3;
        permsHtml = displayed + (moreCount > 0 ? `<span class="badge badge-secondary" style="font-size: 10px;" title="${tok.permissions.slice(3).join(', ')}">+${moreCount}</span>` : '');
      } else {
        permsHtml = '<span style="color: var(--text-muted);">无权限</span>';
      }

      // 状态
      const statusHtml = tok.status === 'active'
        ? '<span class="badge badge-success">生效中</span>'
        : '<span class="badge badge-danger">已吊销</span>';

      // 过期时间
      let expiryHtml = '<span style="color: var(--text-muted);">永久有效</span>';
      if (tok.expires_at) {
        const expDate = new Date(tok.expires_at);
        const isExpired = expDate.getTime() < Date.now();
        const dateStr = expDate.toISOString().slice(0, 10);
        expiryHtml = isExpired
          ? `<span style="color: #ef4444; font-weight: 500;" title="${tok.expires_at}">已过期 (${dateStr})</span>`
          : `<span style="color: var(--text-normal);" title="${tok.expires_at}">${dateStr}</span>`;
      }

      // 最后调用
      let lastUsedHtml = '<span style="color: var(--text-muted);">从未使用</span>';
      if (tok.last_used_at) {
        const lastDate = new Date(tok.last_used_at);
        lastUsedHtml = `<span style="font-size: 12px; color: var(--text-normal);">${lastDate.toISOString().replace('T', ' ').slice(0, 16)}</span>`;
      }

      tr.innerHTML = `
        <td><strong style="color: var(--text-primary); font-family: monospace;">${this.escape(tok.name)}</strong></td>
        <td>${permsHtml}</td>
        <td><code style="font-size: 12px; color: #38bdf8;">${this.escape(tok.token_prefix || '—')}</code></td>
        <td>${quotaStr}</td>
        <td>${statusHtml}</td>
        <td>${expiryHtml}</td>
        <td>${lastUsedHtml}</td>
        <td style="max-width: 150px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;" title="${this.escape(tok.description || '')}">${this.escape(tok.description || '—')}</td>
        <td>
          <div style="display: flex; gap: 6px;">
            ${tok.status === 'active'
              ? `<button class="btn btn-warning btn-xs" onclick="app.toggleRevokeToken('${tok.id}', 'revoke');">吊销</button>`
              : `<button class="btn btn-success btn-xs" onclick="app.toggleRevokeToken('${tok.id}', 'enable');">启用</button>`
            }
            <button class="btn btn-danger btn-xs" onclick="app.deleteAPIToken('${tok.id}', '${this.escape(tok.name)}');">删除</button>
          </div>
        </td>
      `;
      tbody.appendChild(tr);
    });
  },

  openCreateTokenModal() {
    const nameEl = document.getElementById("token-name");
    if (nameEl) nameEl.value = "";
    const descEl = document.getElementById("token-desc");
    if (descEl) descEl.value = "";
    const quotaEl = document.getElementById("token-quota-select");
    if (quotaEl) quotaEl.value = "10737418240";
    const expiryEl = document.getElementById("token-expiry-select");
    if (expiryEl) expiryEl.value = "30";

    this.renderPermissionCheckboxes('token', ['archive:upload']);
    this.openModal("modal-create-token");
  },

  applyTokenPreset(preset) {
    const checkboxes = document.querySelectorAll(".token-perm-checkbox");
    checkboxes.forEach(cb => {
      if (preset === 'all') {
        cb.checked = true;
      } else if (preset === 'none') {
        cb.checked = false;
      } else if (preset === 'ci_upload') {
        cb.checked = cb.value === 'archive:upload';
      } else if (preset === 'read_only') {
        cb.checked = ['archive:view', 'search:query', 'diff:view'].includes(cb.value);
      } else if (preset === 'pipeline') {
        cb.checked = ['archive:upload', 'archive:view', 'search:query', 'diff:view'].includes(cb.value);
      }
    });
  },

  async submitCreateToken() {
    const nameEl = document.getElementById("token-name");
    const name = nameEl ? nameEl.value.trim() : "";
    if (!name) {
      alert("请输入 Token 独立名称");
      return;
    }
    const descEl = document.getElementById("token-desc");
    const desc = descEl ? descEl.value.trim() : "";
    const quotaEl = document.getElementById("token-quota-select");
    const quota = quotaEl ? parseInt(quotaEl.value, 10) : 0;
    const expiryEl = document.getElementById("token-expiry-select");
    const expiresInDays = expiryEl ? parseInt(expiryEl.value, 10) : 0;

    const checkboxes = document.querySelectorAll(".token-perm-checkbox:checked");
    const permissions = Array.from(checkboxes).map(cb => cb.value);

    if (permissions.length === 0) {
      alert("请至少选择一项允许的操作权限");
      return;
    }

    const btn = document.getElementById("btn-submit-create-token");
    if (btn) {
      btn.disabled = true;
      btn.textContent = "正在生成安全凭证...";
    }

    try {
      const res = await this.api("/api/tokens", "POST", {
        name: name,
        description: desc,
        space_quota_bytes: quota,
        expires_in_days: expiresInDays,
        permissions: permissions
      });

      if (!res.ok) {
        const errText = await res.text();
        throw new Error(errText);
      }

      const tokenData = await res.json();
      this.closeModal("modal-create-token");
      this.loadAPITokens();
      this.showTokenResultModal(tokenData);
    } catch (e) {
      alert("创建 API Token 失败: " + e.message);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "🔑 生成 API Token";
      }
    }
  },

  showTokenResultModal(tokenData) {
    const nameEl = document.getElementById("token-result-name");
    if (nameEl) nameEl.textContent = tokenData.name;
    const valEl = document.getElementById("token-result-value");
    if (valEl) valEl.value = tokenData.token;

    const origin = window.location.origin;
    const curlUpload = `curl -X POST "${origin}/api/archives/upload" \\
  -H "Authorization: Bearer ${tokenData.token}" \\
  -F "file=@/path/to/dist-logs.tar.gz" \\
  -F "target_node_id=auto" \\
  -F "tags=CI-Build-${new Date().toISOString().slice(0, 10)}" \\
  -F "remark=CI流水线自动化归档"`;

    const curlList = `curl -s "${origin}/api/archives" \\
  -H "Authorization: Bearer ${tokenData.token}"`;

    const preUpload = document.getElementById("token-curl-upload");
    if (preUpload) preUpload.textContent = curlUpload;
    const preList = document.getElementById("token-curl-list");
    if (preList) preList.textContent = curlList;

    this.openModal("modal-token-result");
  },

  copyTokenResult(elementId) {
    const el = document.getElementById(elementId);
    if (!el) return;
    const text = el.value || el.textContent;
    if (!text) return;
    this.copyToClipboard(text).then(ok => {
      if (ok) {
        if (typeof this.toastSuccess === 'function') {
          this.toastSuccess("已成功复制到剪贴板！");
        } else if (typeof this.showToast === 'function') {
          this.showToast("已成功复制到剪贴板！", "success");
        } else {
          alert("✔ 已复制到剪贴板！");
        }
      } else {
        if (typeof el.select === 'function') el.select();
        alert("自动复制失败，请手动选取文本后按 Ctrl+C / Cmd+C 复制");
      }
    });
  },

  async toggleRevokeToken(id, action) {
    const actionName = action === 'revoke' ? '吊销' : '重新启用';
    const ok = await this.confirmModal({
      title: `${actionName} API Token`,
      message: `确定要${actionName}该 API Token 凭证吗？`,
      description: action === 'revoke' ? '⚠️ 吊销后，使用该 Token 的自动化脚本与 CI/CD 流水线将立即失去接口访问权限。' : '启用后该 Token 将恢复有效。',
      type: action === 'revoke' ? 'warning' : 'primary',
      confirmText: `确定${actionName}`,
      cancelText: '取消'
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/tokens/${id}/${action}`, "POST");
      if (!res.ok) {
        const err = await res.text();
        throw new Error(err);
      }
      this.showToast(`Token 已成功${actionName}！`, "success");
      this.loadAPITokens();
    } catch (e) {
      alert(`${actionName}失败: ` + e.message);
    }
  },

  async deleteAPIToken(id, name) {
    const ok = await this.confirmModal({
      title: "删除 API Token",
      message: `确定要彻底删除 API Token【<strong style="color: #f87171;">${this.escape(name)}</strong>】吗？`,
      description: "⚠️ 警告：删除后该 Token 记录将被彻底移除，不可恢复！",
      type: "danger",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/tokens/${id}`, "DELETE");
      if (!res.ok) {
        const err = await res.text();
        throw new Error(err);
      }
      this.showToast(`API Token【${name}】已成功删除！`, "success");
      this.loadAPITokens();
    } catch (e) {
      alert("删除失败: " + e.message);
    }
  },

  async loadSandboxImages() {
    const tbody = document.querySelector("#table-sandbox-images tbody");
    const statusEl = document.getElementById("sandbox-images-status");
    if (!tbody) return;
    try {
      const res = await this.api("/api/sandbox/images");
      if (!res.ok) {
        if (res.status === 403) {
          tbody.innerHTML = '<tr><td colspan="7" style="text-align:center;color:var(--text-muted);">仅管理员可查看和管理离线沙箱镜像</td></tr>';
          return;
        }
        throw new Error(await res.text());
      }
      const data = await res.json();
      const images = Array.isArray(data.images) ? data.images : [];
      const nodes = Array.isArray(data.nodes) ? data.nodes : [];
      const totalContainers = nodes.reduce((sum, n) => sum + ((n.sandbox_status && n.sandbox_status.active_containers) ? n.sandbox_status.active_containers : 0), 0);
      if (statusEl) {
        const readyNodes = nodes.filter(n => n.sandbox_status && n.sandbox_status.docker_available).length;
        statusEl.textContent = `已登记镜像: ${images.length} 个 | Docker 可用节点: ${readyNodes}/${nodes.length} | 运行中 Docker 容器: ${totalContainers} 个`;
      }
      const nodesEl = document.getElementById("sandbox-images-nodes");
      if (nodesEl) {
        nodesEl.innerHTML = nodes.map(n => {
          const sb = n.sandbox_status;
          const avail = sb && sb.docker_available;
          const cnt = avail ? (sb.active_containers || 0) : 0;
          const color = !avail ? "#94a3b8" : cnt > 0 ? "#3b82f6" : "#22c55e";
          const title = avail ? `镜像: ${sb.default_image || '未设置'} | Python: ${sb.python_version || '-'}` : ((sb && sb.error) || "Docker 不可用");
          const label = avail ? `🐳 运行中 ${cnt}` : "Docker 不可用";
          return `<span title="${this.escape(title)}" style="display:inline-flex;align-items:center;gap:4px;padding:3px 9px;border-radius:12px;font-size:11px;border:1px solid ${color};color:${color};background:rgba(148,163,184,0.06);"><strong>${this.escape(n.name || n.id)}</strong> · ${label}</span>`;
        }).join("");
      }
      if (images.length === 0) {
        tbody.innerHTML = '<tr><td colspan="7" style="text-align:center;color:var(--text-muted);">暂无离线沙箱镜像，请点击右上角上传 .tar / .tar.gz 镜像包</td></tr>';
        return;
      }
      tbody.innerHTML = images.map(img => {
        const sizeMB = ((img.size_bytes || 0) / (1024 * 1024)).toFixed(1) + " MB";
        const shaShort = (img.sha256 || "").slice(0, 12);
        const statuses = img.node_statuses || {};
        const nodeBadges = nodes.map(n => {
          const st = statuses[n.id];
          const label = st ? st.status : "未下发";
          const color = label === "ready" ? "#22c55e" : label === "failed" ? "#ef4444" : "#94a3b8";
          const title = st && st.error ? this.escape(st.error) : "";
          return `<span title="${title}" style="display:inline-block;margin:2px 4px 2px 0;padding:1px 6px;border-radius:10px;font-size:11px;border:1px solid ${color};color:${color};">${this.escape(n.name || n.id)}: ${this.escape(label)}</span>`;
        }).join("");
        const defBadge = img.is_default ? ' <span class="badge badge-success" style="font-size:10px;">默认</span>' : "";
        return `<tr>
          <td><strong>${this.escape(img.repo_tag || img.filename)}</strong>${defBadge}</td>
          <td>${this.escape(img.arch || "-")}</td>
          <td>${sizeMB}</td>
          <td>${this.escape(img.python_version || "-")}</td>
          <td><code>${this.escape(shaShort)}</code></td>
          <td>${nodeBadges || "-"}</td>
          <td style="white-space:nowrap;">
            <button class="btn btn-primary btn-xs" type="button" onclick="app.deploySandboxImage('${this.escape(img.id)}')">下发全部</button>
            ${img.is_default ? "" : `<button class="btn btn-secondary btn-xs" type="button" onclick="app.setDefaultSandboxImage('${this.escape(img.id)}')">设为默认</button>`}
            <button class="btn btn-danger btn-xs" type="button" onclick="app.deleteSandboxImage('${this.escape(img.id)}','${this.escape(img.repo_tag || img.filename)}')">删除</button>
          </td>
        </tr>`;
      }).join("");
    } catch (e) {
      tbody.innerHTML = `<tr><td colspan="7" style="text-align:center;color:#ef4444;">加载失败: ${this.escape(e.message)}</td></tr>`;
    }
  },

  async handleUploadSandboxImage(event) {
    const file = event && event.target && event.target.files ? event.target.files[0] : null;
    if (!file) return;
    const fd = new FormData();
    fd.append("file", file);
    try {
      const token = localStorage.getItem("token") || "";
      const res = await fetch("/api/sandbox/images", {
        method: "POST",
        headers: token ? { Authorization: "Bearer " + token } : {},
        body: fd
      });
      if (!res.ok) throw new Error(await res.text());
      this.showToast(`沙箱镜像 ${file.name} 导入成功`, "success");
      await this.loadSandboxImages();
    } catch (e) {
      alert("镜像导入失败: " + e.message);
    } finally {
      event.target.value = "";
    }
  },

  async deploySandboxImage(id) {
    try {
      const res = await this.api(`/api/sandbox/images/${encodeURIComponent(id)}/deploy`, "POST", { all: true });
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      const acc = (data.accepted || []).length;
      const rej = Object.keys(data.rejected || {}).length;
      this.showToast(`已启动下发: 接受 ${acc} 个节点, 拦截 ${rej} 个节点`, rej > 0 ? "warning" : "success");
      setTimeout(() => this.loadSandboxImages(), 1500);
    } catch (e) {
      alert("下发失败: " + e.message);
    }
  },

  async setDefaultSandboxImage(id) {
    try {
      const res = await this.api(`/api/sandbox/images/${encodeURIComponent(id)}/set-default`, "POST", {});
      if (!res.ok) throw new Error(await res.text());
      this.showToast("已切换默认沙箱镜像", "success");
      await this.loadSandboxImages();
    } catch (e) {
      alert("设置默认镜像失败: " + e.message);
    }
  },

  async deleteSandboxImage(id, label) {
    const ok = await this.confirmModal({
      title: "删除沙箱镜像",
      message: `确定删除离线沙箱镜像【<strong>${this.escape(label)}</strong>】吗？`,
      type: "danger",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;
    try {
      const res = await this.api(`/api/sandbox/images/${encodeURIComponent(id)}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      this.showToast("沙箱镜像已删除", "success");
      await this.loadSandboxImages();
    } catch (e) {
      alert("删除失败: " + e.message);
    }
  },

  });
})();
