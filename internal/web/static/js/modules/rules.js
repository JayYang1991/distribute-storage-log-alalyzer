// 分布式系统日志分析系统 - 故障特征规则库、误报过滤与预处理清洗规则模块

(function() {
  const app = window.app || {};
  Object.assign(app, {
  // ================= 规则与引擎中心 分段子导航切换 =================

  switchRulesSubTab(tabId) {
    if (['skills', 'runtimes'].includes(tabId)) {
      return this.switchTab(tabId);
    }
    if (['ai-knowledge', 'multi-agent-admin'].includes(tabId)) {
      this.switchTab('ai-center');
      return this.switchAICenterSubTab(tabId);
    }
    const validTabs = ['service-categories', 'fault-rules', 'noise-shield', 'preprocess', 'chart-scripts', 'extract-scripts', 'version-rules', 'tools'];
    if (!validTabs.includes(tabId)) tabId = 'service-categories';
    this.closeMultiAgentCenter();
    this.activeRulesSubTab = tabId;

    const stageMap = {
      'extract-scripts': { stage: '1', stageLabel: '① 接入与识别', label: '定制解压脚本' },
      'service-categories': { stage: '1', stageLabel: '① 接入与识别', label: '系统服务定义' },
      'version-rules': { stage: '1', stageLabel: '① 接入与识别', label: '版本识别规则' },
      'preprocess': { stage: '2', stageLabel: '② 清洗与诊断', label: '日志清洗与预处理' },
      'fault-rules': { stage: '2', stageLabel: '② 清洗与诊断', label: '故障匹配特征库' },
      'noise-shield': { stage: '2', stageLabel: '② 清洗与诊断', label: '误报消噪白名单' },
      'chart-scripts': { stage: '3', stageLabel: '③ 可视化与工具', label: '时序图表脚本库' },
      'tools': { stage: '3', stageLabel: '③ 可视化与工具', label: '工具程序库' }
    };
    const meta = stageMap[tabId] || stageMap['service-categories'];

    validTabs.forEach(t => {
      const btn = document.getElementById(`rules-subtab-btn-${t}`);
      if (btn) {
        btn.classList.toggle('btn-primary', t === tabId);
        btn.classList.toggle('btn-secondary', t !== tabId);
        if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-selected', String(t === tabId));
      }
      const view = document.getElementById(`rules-view-${t}`);
      if (view) {
        view.style.display = t === tabId ? 'block' : 'none';
      }
    });

    if (typeof document !== 'undefined' && typeof document.querySelectorAll === 'function') {
      document.querySelectorAll('.rules-pipeline-group[data-pipeline-stage]').forEach(grp => {
        const isStage = grp.dataset && grp.dataset.pipelineStage === meta.stage;
        if (grp.classList && typeof grp.classList.toggle === 'function') {
          grp.classList.toggle('is-active-stage', Boolean(isStage));
        }
      });
    }
    if (this.activeTab === 'rules' && typeof this.setPageBreadcrumb === 'function') {
      this.setPageBreadcrumb([meta.stageLabel, meta.label]);
    }

    const pipelineHints = {
      'extract-scripts': '阶段 ① 接入与识别 · 定义自定义解压脚本，处理特殊压缩格式、嵌套归档与目录结构重组。',
      'service-categories': '阶段 ① 接入与识别 · 定义系统服务分类与匹配特征，作为后续版本识别、诊断规则与图表脚本的归属锚点。',
      'version-rules': '阶段 ① 接入与识别 · 在归档入库时自动识别软件组件版本号，辅助精准匹配对应版本规则与知识库。',
      'preprocess': '阶段 ② 清洗与诊断 · 在日志检索与诊断前执行字段脱敏、时间归一化及结构化清洗流水线。',
      'fault-rules': '阶段 ② 清洗与诊断 · 维护故障特征匹配规则，对日志归档进行自动化根因命中与严重度定级。',
      'noise-shield': '阶段 ② 清洗与诊断 · 维护良性或偶发误报日志消噪白名单，减少无效告警对 AI 诊断的干扰。',
      'chart-scripts': '阶段 ③ 可视化与工具 · 注册时序指标与火焰图解析脚本，为归档图表全景与跨机对比提供数据。',
      'tools': '阶段 ③ 可视化与工具 · 管理可随归档诊断与 AI 排查调用的离线分析工具程序库。'
    };
    const hintEl = document.getElementById('rules-pipeline-hint');
    if (hintEl && pipelineHints[tabId]) {
      hintEl.innerText = pipelineHints[tabId];
    }

    // 触发对应子视图的按需刷新
    if (tabId === 'service-categories') {
      if (typeof this.renderCategoriesTable === 'function') this.renderCategoriesTable();
    } else if (tabId === 'fault-rules') {
      if (typeof this.renderRules === 'function') this.renderRules();
    } else if (tabId === 'noise-shield') {
      if (typeof this.renderNoisePageRules === 'function') this.renderNoisePageRules();
    } else if (tabId === 'preprocess') {
      if (typeof this.renderPreprocessRules === 'function') this.renderPreprocessRules();
    } else if (tabId === 'chart-scripts') {
      if (typeof this.renderChartScripts === 'function') this.renderChartScripts();
    } else if (tabId === 'extract-scripts') {
      if (typeof this.renderExtractScripts === 'function') this.renderExtractScripts();
    } else if (tabId === 'version-rules') {
      if ((!this.categories || this.categories.length === 0) && typeof this.loadCategories === 'function') {
        this.loadCategories();
      }
      if (typeof this.renderVersionRules === 'function') this.renderVersionRules();
    } else if (tabId === 'tools') {
      if (typeof this.renderTools === 'function') this.renderTools();
    }
  },

  // ================= AI 配置中心 分段子导航切换 =================

  switchAICenterSubTab(tabId) {
    if (tabId === 'skills' || tabId === 'runtimes') {
      return this.switchTab(tabId);
    }
    const validTabs = ['ai-knowledge', 'multi-agent-admin'];
    if (!validTabs.includes(tabId)) tabId = 'ai-knowledge';
    this.closeMultiAgentCenter();
    this.activeAICenterSubTab = tabId;

    validTabs.forEach(t => {
      const btn = document.getElementById(`ai-subtab-btn-${t}`);
      if (btn) {
        btn.classList.toggle('btn-primary', t === tabId);
        btn.classList.toggle('btn-secondary', t !== tabId);
        if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-selected', String(t === tabId));
      }
      const view = document.getElementById(`rules-view-${t}`);
      if (view) {
        view.style.display = t === tabId ? 'block' : 'none';
      }
    });

    if (this.activeTab === 'ai-center' && typeof this.setPageBreadcrumb === 'function') {
      if (tabId === 'multi-agent-admin') {
        this.setPageBreadcrumb(['Agent 与协作', this.activeMultiAgentAdminTab === 'bindings' ? '全局治理与配额' : 'Agent 专家']);
      } else {
        this.setPageBreadcrumb(['AI 模型与知识配置']);
      }
    }

    if (tabId === 'multi-agent-admin') {
      return this.loadMultiAgentAdmin();
    } else if (tabId === 'ai-knowledge') {
      if (typeof this.loadAIKnowledgeInline === 'function') {
        this.loadAIKnowledgeInline();
      } else if (typeof this.updateKnowledgeBadges === 'function') {
        this.updateKnowledgeBadges();
      }
    }
  },

  // ================= 服务分类管理 =================

  async loadCategories() {
    try {
      const res = await this.api("/api/categories");
      if (res.ok) {
        this.categories = await res.json();
        this.renderCategoryOptions();
        this.renderCategoriesTable();
      }
    } catch (e) {
      console.error("加载服务分类异常:", e);
    }
  },

  renderCategoryOptions() {
    const filterSelect = document.getElementById("rules-category-filter");
    const cats = this.categories || [{ name: "Generic", remark: "通用 Linux 操作系统与底层硬件" }];

    if (filterSelect) {
      const currentVal = filterSelect.value;
      let opts = `<option value="">全部服务分类</option>`;
      opts += cats.map(c => `<option value="${this.escape(c.name)}">${this.escape(c.name)}</option>`).join("");
      filterSelect.innerHTML = opts;
      if (currentVal) filterSelect.value = currentVal;
    }

    if (this.selectedCategories) {
      this.renderCategoryMultiSelect('rule');
      this.renderCategoryMultiSelect('noise');
      this.renderCategoryMultiSelect('glossary');
    }
  },

  splitCategories(str) {
    if (!str) return [];
    return String(str).split(/[,;/|]+/).map(s => s.trim()).filter(Boolean);
  },

  isSameCategorySet(a, b) {
    const setA = new Set(this.splitCategories(a).map(s => s.toLowerCase()));
    const setB = new Set(this.splitCategories(b).map(s => s.toLowerCase()));
    if (setA.size !== setB.size) return false;
    for (const item of setA) {
      if (!setB.has(item)) return false;
    }
    return true;
  },

  noiseCategoriesOverlap(a, b) {
    const listA = this.splitCategories(a);
    const listB = this.splitCategories(b);
    for (const pa of listA) {
      if (pa.toUpperCase() === "ALL" || pa === "*") return true;
    }
    for (const pb of listB) {
      if (pb.toUpperCase() === "ALL" || pb === "*") return true;
    }
    for (const pa of listA) {
      for (const pb of listB) {
        if (pa.toLowerCase() === pb.toLowerCase()) return true;
      }
    }
    return false;
  },

  setCategorySelection(type, valStr) {
    if (!this.selectedCategories) {
      this.selectedCategories = { rule: new Set(['Generic']), noise: new Set(['ALL']), glossary: new Set(['Generic']) };
    }
    const parts = this.splitCategories(valStr);
    if (type === 'rule' || type === 'glossary') {
      if (parts.length === 0) {
        this.selectedCategories[type] = new Set(['Generic']);
      } else {
        this.selectedCategories[type] = new Set(parts);
      }
    } else {
      if (parts.length === 0 || parts.some(p => p.toUpperCase() === 'ALL' || p === '*')) {
        this.selectedCategories.noise = new Set(['ALL']);
      } else {
        this.selectedCategories.noise = new Set(parts);
      }
    }
    this.syncCategoryInput(type);
    this.renderCategoryMultiSelect(type);
  },

  syncCategoryInput(type) {
    if (!this.selectedCategories || !this.selectedCategories[type]) return;
    const val = Array.from(this.selectedCategories[type]).join(", ");
    if (type === 'rule') {
      const el = document.getElementById("rule-storage");
      if (el) el.value = val;
    } else if (type === 'noise') {
      const el = document.getElementById("noise-edit-storage-type");
      if (el) el.value = val;
    } else if (type === 'glossary') {
      const el = document.getElementById("glossary-edit-storage-type");
      if (el) el.value = val;
    }
  },

  toggleCategoryDropdown(type, event) {
    if (event) event.stopPropagation();
    const dropdownId = `${type}-storage-dropdown`;
    const triggerId = `${type}-storage-trigger`;
    const dropdown = document.getElementById(dropdownId);
    const trigger = document.getElementById(triggerId);
    if (!dropdown || !trigger) return;

    const isOpen = dropdown.style.display === 'block';
    document.querySelectorAll(".multi-cat-dropdown").forEach(d => d.style.display = "none");
    document.querySelectorAll(".multi-cat-trigger").forEach(t => t.classList.remove("active"));

    if (!isOpen) {
      dropdown.style.display = 'block';
      trigger.classList.add('active');
      this.renderCategoryMultiSelect(type);
    }
  },

  toggleCategorySelect(type, catName, event) {
    if (event) event.stopPropagation();
    if (!this.selectedCategories) {
      this.selectedCategories = { rule: new Set(['Generic']), noise: new Set(['ALL']), glossary: new Set(['Generic']) };
    }
    const set = this.selectedCategories[type] || new Set(['Generic']);
    this.selectedCategories[type] = set;
    if (type === 'noise') {
      if (catName === 'ALL') {
        set.clear();
        set.add('ALL');
      } else {
        set.delete('ALL');
        if (set.has(catName)) {
          set.delete(catName);
          if (set.size === 0) set.add('ALL');
        } else {
          set.add(catName);
        }
      }
    } else {
      if (set.has(catName)) {
        set.delete(catName);
        if (set.size === 0) {
          set.add('Generic');
        }
      } else {
        set.add(catName);
      }
    }
    this.syncCategoryInput(type);
    this.renderCategoryMultiSelect(type);
  },

  removeSelectedCategory(type, catName, event) {
    if (event) event.stopPropagation();
    this.toggleCategorySelect(type, catName, event);
  },

  renderCategoryMultiSelect(type) {
    if (!this.selectedCategories) {
      this.selectedCategories = { rule: new Set(['Generic']), noise: new Set(['ALL']), glossary: new Set(['Generic']) };
    }
    const set = this.selectedCategories[type] || new Set(['Generic']);
    this.selectedCategories[type] = set;
    const triggerId = `${type}-storage-trigger`;
    const dropdownId = `${type}-storage-dropdown`;
    const trigger = document.getElementById(triggerId);
    const dropdown = document.getElementById(dropdownId);
    if (!trigger) return;

    const selectedList = Array.from(set);
    if (selectedList.length === 0) {
      trigger.innerHTML = `<span class="multi-cat-placeholder" style="color: var(--text-muted); font-size: 12px;">点击选择服务类型...</span><span class="multi-cat-arrow">▼</span>`;
    } else {
      const tagsHtml = selectedList.map(name => {
        return `<span class="multi-cat-tag">` +
          `<span>${this.escape(name)}</span>` +
          `<span class="multi-cat-tag-remove" onclick="app.removeSelectedCategory('${type}', '${this.escape(name)}', event)">&times;</span>` +
          `</span>`;
      }).join("");
      trigger.innerHTML = tagsHtml + `<span class="multi-cat-arrow">▼</span>`;
    }

    if (!dropdown) return;

    const cats = (this.categories && this.categories.length > 0) ? this.categories : [{ name: "Generic", remark: "通用 Linux 操作系统与底层硬件" }];
    let html = "";

    if (type === 'noise') {
      const isAllChecked = set.has('ALL');
      html += `
        <label class="multi-cat-option">
          <input type="checkbox" ${isAllChecked ? 'checked' : ''} onchange="app.toggleCategorySelect('noise', 'ALL', event)">
          <span><strong>ALL</strong> <span style="color: #34d399; font-size: 11px;">(全部服务通用白名单)</span></span>
        </label>
      `;
    }

    cats.forEach(c => {
      const isChecked = set.has(c.name);
      html += `
        <label class="multi-cat-option">
          <input type="checkbox" ${isChecked ? 'checked' : ''} onchange="app.toggleCategorySelect('${type}', '${this.escape(c.name)}', event)">
          <span><strong>${this.escape(c.name)}</strong>${c.remark ? ` <span style="color: var(--text-muted); font-size: 11px;">(${this.escape(c.remark)})</span>` : ''}</span>
        </label>
      `;
    });

    dropdown.innerHTML = html;
  },

  openCategoryManagementModal() {
    this.switchTab("rules");
    this.switchRulesSubTab("service-categories");
  },

  renderCategoriesTable() {
    const countEl = document.getElementById("subtab-services-count");
    if (countEl) countEl.innerText = (this.categories || []).length;

    // 更新系统服务定义顶部 Stats Grid 指标
    const catCount = (this.categories || []).length;
    const ruleCount = (this.rules || []).length;
    const arcCount = (this.archives || []).length;
    const elCatTotal = document.getElementById("stat-cat-total");
    if (elCatTotal) elCatTotal.innerText = catCount;
    const elCatRules = document.getElementById("stat-cat-rules");
    if (elCatRules) elCatRules.innerText = ruleCount;
    const elCatArchives = document.getElementById("stat-cat-archives");
    if (elCatArchives) elCatArchives.innerText = arcCount;

    const tbody = document.querySelector("#table-categories tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    const cats = this.categories || [];
    if (cats.length === 0) {
      tbody.innerHTML = `<tr><td colspan="5" style="text-align: center; color: var(--text-dim); padding: 20px;">暂无分类</td></tr>`;
      return;
    }

    const canManageCat = this.currentUser?.role === "admin" || (typeof this.hasPermission === "function" && this.hasPermission("category:manage"));

    cats.forEach(c => {
      const tr = document.createElement("tr");
      const isBuiltin = !!c.is_builtin || c.name === "Generic";
      const actionsHtml = canManageCat ? `
        <button data-config-permission="category:manage" class="btn btn-secondary btn-xs" onclick="app.openEditCategoryModal('${c.id}')" title="编辑分类备注与识别特征">✏️ 编辑</button>
        ${!isBuiltin ? `<button data-config-permission="category:manage" class="btn btn-danger btn-xs" onclick="app.deleteCategory('${c.id}', '${this.escape(c.name)}')" title="删除该分类" style="margin-left: 4px;">🗑️ 删除</button>` : `<button class="btn btn-secondary btn-xs" disabled style="opacity: 0.5; margin-left: 4px;" title="系统内置基础分类不可删除">🔒 内置</button>`}
      ` : `<span style="font-size: 11px; color: var(--text-dim);">只读</span>`;
      tr.innerHTML = `
        <td><strong>${this.escape(c.name)}</strong></td>
        <td>${this.escape(c.remark || '-')}</td>
        <td><code style="font-size: 11px; color: #38bdf8; background: rgba(56, 189, 248, 0.1); padding: 2px 6px; border-radius: 4px;">${this.escape(c.detect_pattern || '-')}</code></td>
        <td>${isBuiltin ? '<span class="badge badge-primary">系统内置基础</span>' : '<span class="badge badge-info">用户自定义</span>'}</td>
        <td>${actionsHtml}</td>
      `;
      tbody.appendChild(tr);
    });
  },

  openCreateCategoryModal() {
    document.getElementById("category-id").value = "";
    document.getElementById("category-name").value = "";
    document.getElementById("category-name").disabled = false;
    document.getElementById("category-remark").value = "";
    document.getElementById("category-detect-pattern").value = "";
    document.getElementById("category-modal-title").innerText = "➕ 添加自定义服务分类";
    this.openModal("modal-category-edit");
  },

  openEditCategoryModal(id) {
    const cat = (this.categories || []).find(c => c.id === id);
    if (!cat) return;
    document.getElementById("category-id").value = cat.id;
    document.getElementById("category-name").value = cat.name;
    document.getElementById("category-name").disabled = (cat.is_builtin || cat.name === "Generic");
    document.getElementById("category-remark").value = cat.remark || "";
    document.getElementById("category-detect-pattern").value = cat.detect_pattern || "";
    document.getElementById("category-modal-title").innerText = "✏️ 编辑服务分类";
    this.openModal("modal-category-edit");
  },

  async submitCategory() {
    const id = document.getElementById("category-id").value.trim();
    const name = document.getElementById("category-name").value.trim();
    const remark = document.getElementById("category-remark").value.trim();
    const detectPattern = document.getElementById("category-detect-pattern").value.trim();

    if (!name) {
      alert("服务分类名称不能为空");
      return;
    }

    const payload = {
      name,
      remark,
      detect_pattern: detectPattern
    };

    try {
      let res;
      if (id) {
        res = await this.api(`/api/categories/${id}`, "PUT", payload);
      } else {
        res = await this.api("/api/categories", "POST", payload);
      }

      if (res.ok) {
        this.closeModal("modal-category-edit");
        await this.loadCategories();
      } else {
        const text = await res.text();
        alert("保存服务分类失败: " + text);
      }
    } catch (e) {
      console.error(e);
      alert("保存服务分类发生网络异常: " + e.message);
    }
  },

  async deleteCategory(id, name) {
    const ok = await this.confirmModal({
      title: "删除服务分类",
      message: `确定要删除服务分类【<strong style="color: #38bdf8;">${this.escape(name)}</strong>】吗？`,
      description: "⚠️ 说明：删除后属于该分类的规则依然保留，但解压归档包将不会自动归为此分类。",
      type: "warning",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/categories/${id}`, "DELETE");
      if (res.ok) {
        this.toastSuccess(`服务分类【${name}】已成功删除！`);
        await this.loadCategories();
      } else {
        const text = await res.text();
        alert("删除失败: " + text);
      }
    } catch (e) {
      console.error(e);
      alert("删除失败: " + e.message);
    }
  },

  // ================= 规则管理 =================

  async loadRules() {
    try {
      await this.loadCategories();
      const res = await this.api("/api/rules");
      if (res.ok) {
        this.rules = await res.json();
        this.renderRules();
      }
    } catch (e) {
      console.error(e);
    }
  },

  onRulesSearchInput(q) {
    this.rulesSearchQuery = (q || "").trim();
    this.rulesCurrentPage = 1;
    this.renderRules();
  },

  onRulesCategoryFilter(cat) {
    this.rulesCategoryFilter = (cat || "").trim();
    this.rulesCurrentPage = 1;
    this.renderRules();
  },

  onRulesStatusFilter(status) {
    this.rulesStatusFilter = (status || "").trim();
    this.rulesCurrentPage = 1;
    this.renderRules();
  },

  renderRules() {
    const countEl = document.getElementById("subtab-fault-rules-count");
    if (countEl) countEl.innerText = (this.rules || []).length;

    // 更新特征库顶部 Stats Grid 指标
    const allRules = this.rules || [];
    let originCount = 0;
    let symptomCount = 0;
    let enabledCount = 0;
    allRules.forEach(r => {
      if (!r.role || r.role === 'origin') originCount++;
      else if (r.role === 'symptom') symptomCount++;
      if (r.enabled !== false) enabledCount++;
    });
    const elTotal = document.getElementById("stat-rules-total");
    if (elTotal) elTotal.innerText = allRules.length;
    const elOrigin = document.getElementById("stat-rules-origin");
    if (elOrigin) elOrigin.innerText = originCount;
    const elSymptom = document.getElementById("stat-rules-symptom");
    if (elSymptom) elSymptom.innerText = symptomCount;
    const elEnabled = document.getElementById("stat-rules-enabled");
    if (elEnabled) elEnabled.innerText = allRules.length > 0 ? `${enabledCount} / ${allRules.length}` : "0";

    const tbody = document.querySelector("#table-rules tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    let list = this.rules || [];
    if (this.rulesCategoryFilter) {
      const filterLower = this.rulesCategoryFilter.toLowerCase();
      list = list.filter(r => {
        const cats = this.splitCategories(r.storage_type || "Generic").map(s => s.toLowerCase());
        return cats.includes(filterLower) || cats.includes("all");
      });
    }
    if (this.rulesStatusFilter) {
      if (this.rulesStatusFilter === "enabled") {
        list = list.filter(r => r.enabled !== false);
      } else if (this.rulesStatusFilter === "disabled") {
        list = list.filter(r => r.enabled === false);
      }
    }
    if (this.rulesSearchQuery) {
      const q = this.rulesSearchQuery.toLowerCase();
      list = list.filter(r => {
        return (r.name && r.name.toLowerCase().includes(q)) ||
               (r.pattern && r.pattern.toLowerCase().includes(q)) ||
               (r.storage_type && r.storage_type.toLowerCase().includes(q)) ||
               (r.description && r.description.toLowerCase().includes(q)) ||
               (r.suggestion && r.suggestion.toLowerCase().includes(q)) ||
               (r.role && r.role.toLowerCase().includes(q)) ||
               (q === "origin" || q === "根因" || q === "诱发根因" ? (!r.role || r.role === "origin") : false) ||
               (q === "symptom" || q === "伴生" || q === "衍生表象" ? (r.role === "symptom") : false) ||
               (q === "l1" || q === "硬件" || q === "物理硬件" || q === "物理硬件层" ? r.layer === 1 : false) ||
               (q === "l2" || q === "内核" || q === "系统内核" || q === "系统内核层" ? r.layer === 2 : false) ||
               (q === "l3" || q === "持久化" || q === "持久化层" || q === "存储" || q === "核心" ? r.layer === 3 : false) ||
               (q === "l4" || q === "服务" || q === "服务层" || q === "网关" || q === "接入" ? r.layer === 4 : false) ||
               (q === "l5" || q === "业务" || q === "计算" || q === "计算业务" || q === "计算业务层" ? r.layer === 5 : false) ||
               (r.file_path_pattern && r.file_path_pattern.toLowerCase().includes(q));
      });
    }

    const totalCount = list.length;
    const totalPages = Math.max(1, Math.ceil(totalCount / this.rulesPageSize));
    if (this.rulesCurrentPage > totalPages) this.rulesCurrentPage = totalPages;
    if (this.rulesCurrentPage < 1) this.rulesCurrentPage = 1;

    const start = (this.rulesCurrentPage - 1) * this.rulesPageSize;
    const pagedList = list.slice(start, start + this.rulesPageSize);

    if (pagedList.length === 0) {
      tbody.innerHTML = `<tr><td colspan="6" style="text-align: center; color: var(--text-dim); padding: 30px;">未找到匹配条件的故障规则</td></tr>`;
    } else {
      pagedList.forEach(r => {
        const tr = document.createElement("tr");
        tr.className = "expandable-row";
        tr.id = `rule-row-${r.id}`;
        tr.title = "点击整行可展开/收起专家处置建议与详细机理";
        tr.onclick = (e) => {
          if (e.target.closest("button, a, input, select, .dropdown-menu, .badge[onclick]")) return;
          this.toggleRuleDrawer(r.id);
        };

        const sevClass = (r.severity || "info").toLowerCase();
        const pathScope = r.file_path_pattern 
          ? `<code style="font-size: 11px; color: #38bdf8; background: rgba(56, 189, 248, 0.1); padding: 2px 6px; border-radius: 4px;">${this.escape(r.file_path_pattern)}</code>`
          : `<span class="badge badge-muted">全部日志</span>`;

        let mappingBadge = "";
        const mapKeys = r.value_mapping ? Object.keys(r.value_mapping) : [];
        if (mapKeys.length > 0) {
          const mapSummary = mapKeys.map(k => {
            if (k.startsWith('[') && k.includes(']')) {
              const bEnd = k.indexOf(']');
              const grp = k.substring(1, bEnd);
              const raw = k.substring(bEnd + 1);
              return `[分组:${grp}] ${raw} ➔ ${r.value_mapping[k]}`;
            }
            return `[全局] ${k} ➔ ${r.value_mapping[k]}`;
          }).join("\n");
          mappingBadge = `<span class="badge badge-info" style="font-size: 10.5px; cursor: help;" title="${this.escape(mapSummary)}">🔀 含 ${mapKeys.length} 组动态映射</span>`;
        }

        const layerInfo = this.getRuleLayerBadge(r.layer);
        const roleInfo = r.role === "symptom"
          ? `<span class="badge" style="background: rgba(148, 163, 184, 0.15); color: #94a3b8; border: 1px solid rgba(148, 163, 184, 0.3); font-size: 10px;">🔗 伴生表象</span>`
          : `<span class="badge" style="background: rgba(239, 68, 68, 0.15); color: #f87171; border: 1px solid rgba(239, 68, 68, 0.35); font-size: 10px;">🎯 诱发根因</span>`;

        if (r.enabled === false) {
          tr.style.opacity = "0.62";
        }

        const statusBadge = this.hasPermission("rule:edit")
          ? `<span class="badge ${r.enabled !== false ? "badge-success" : "badge-danger"}" style="cursor: pointer; user-select: none; font-size: 11px; padding: 3px 8px;" onclick="app.toggleRuleEnabled('${r.id}', ${r.enabled === false})" title="点击快捷切换启用/禁用状态">${r.enabled !== false ? "🟢 已启用" : "⚪ 已禁用"}</span>`
          : `<span class="badge ${r.enabled !== false ? "badge-success" : "badge-muted"}">${r.enabled !== false ? "已启用" : "已禁用"}</span>`;

        const canEdit = this.hasPermission("rule:edit");
        const canDelete = this.hasPermission("rule:delete");

        tr.innerHTML = `
          <td>
            <div style="display: flex; align-items: center; min-width: 170px;">
              <span class="expand-trigger-btn" id="expand-icon-${r.id}" title="点击展开/收起完整机理与专家建议">▶</span>
              <div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap;">
                <strong>${this.escape(r.name)}</strong>
                <span class="badge badge-muted" style="font-size: 9.5px; margin-left: 5px;">${r.is_regex ? "正则" : "关键词"}</span>
              </div>
            </div>
          </td>
          <td>
            <div style="display: flex; align-items: center; gap: 4px; flex-wrap: wrap;">
              <span class="badge badge-${sevClass}">${r.severity}</span>
              ${layerInfo}
              ${roleInfo}
            </div>
          </td>
          <td>
            <code style="font-size: 11px; max-width: 260px; display: inline-block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; vertical-align: middle; background: rgba(255, 255, 255, 0.04); padding: 2px 6px; border-radius: 4px;" title="${this.escape(r.pattern)}">${this.escape(r.pattern)}</code>
          </td>
          <td class="col-priority-low">
            <div style="display: flex; flex-wrap: wrap; gap: 3px;">
              ${this.splitCategories(r.storage_type || "Generic").map(c => `<span class="badge badge-info" style="font-size: 10px;">${this.escape(c)}</span>`).join("")}
            </div>
          </td>
          <td>${statusBadge}</td>
          <td style="text-align: right;">
            <div style="display: inline-flex; gap: 5px; align-items: center; justify-content: flex-end;">
              ${canEdit ? `<button class="btn btn-secondary btn-xs" onclick="app.openEditRuleModal('${r.id}')" style="font-size: 11px; padding: 2px 7px;">编辑</button>` : ''}
              ${canEdit ? `<button class="btn ${r.enabled !== false ? 'btn-warning' : 'btn-success'} btn-xs" onclick="app.toggleRuleEnabled('${r.id}', ${r.enabled === false})" style="font-size: 11px; padding: 2px 6px;" title="${r.enabled !== false ? '点击禁用该规则' : '点击启用该规则'}">${r.enabled !== false ? '禁用' : '启用'}</button>` : ''}
              ${canDelete ? `<button class="btn btn-danger btn-xs" onclick="app.deleteRule('${r.id}')" style="font-size: 11px; padding: 2px 6px;">删除</button>` : ''}
              ${!canEdit && !canDelete ? '<span style="color: var(--text-dim); font-size: 11px;">只读</span>' : ''}
            </div>
          </td>
        `;
        tbody.appendChild(tr);

        // 渐进式详情抽屉行 (深读大段文本)
        const drawerTr = document.createElement("tr");
        drawerTr.className = "row-detail-drawer";
        drawerTr.id = `rule-drawer-${r.id}`;
        drawerTr.style.display = "none";
        drawerTr.innerHTML = `
          <td colspan="6">
            <div class="drawer-content-box">
              <div class="drawer-grid">
                <div>
                  <div style="display: flex; align-items: center; justify-content: space-between; margin-bottom: 6px;">
                    <h6 style="color: #38bdf8; font-size: 12px; margin: 0; font-weight: 600;">📋 故障机理与描述模板</h6>
                    <span style="font-size: 10.5px; color: var(--text-dim); font-family: monospace;">ID: ${this.escape(r.id)}</span>
                  </div>
                  <div style="font-size: 12px; color: var(--text-primary); line-height: 1.6; background: rgba(0,0,0,0.25); padding: 8px 12px; border-radius: 4px; border: 1px solid rgba(255,255,255,0.06); word-break: break-all;">
                    ${r.description ? this.escape(r.description) : '<span style="color: var(--text-dim);">无特定描述模板</span>'}
                  </div>
                  <div style="margin-top: 8px; display: flex; align-items: center; gap: 10px; font-size: 11px; color: var(--text-muted); flex-wrap: wrap;">
                    <span>📂 作用文件: ${pathScope}</span>
                    ${r.suppresses && r.suppresses.length > 0 ? `<span class="badge" style="background: rgba(245, 158, 11, 0.15); color: #fbbf24; font-size: 10px;" title="显式定向抑制">⚡ 抑制 ${r.suppresses.length} 条规则 (${this.escape(r.suppresses.join(', '))})</span>` : ''}
                  </div>
                </div>
                <div>
                  <div style="display: flex; align-items: center; justify-content: space-between; margin-bottom: 6px;">
                    <h6 style="color: #4ade80; font-size: 12px; margin: 0; font-weight: 600;">💡 专家处置建议与排障指南</h6>
                  </div>
                  <div style="font-size: 12px; color: var(--text-secondary); line-height: 1.6; background: rgba(0,0,0,0.25); padding: 8px 12px; border-radius: 4px; border: 1px solid rgba(255,255,255,0.06); word-break: break-all;">
                    ${r.suggestion ? this.escape(r.suggestion) : '<span style="color: var(--text-dim);">暂无特定处置建议</span>'}
                  </div>
                  ${mappingBadge ? `<div style="margin-top: 8px;">${mappingBadge}</div>` : ''}
                </div>
              </div>
            </div>
          </td>
        `;
        tbody.appendChild(drawerTr);
      });
    }

    this.renderRulesPagination(totalCount, totalPages);
  },

  renderRulesPagination(totalCount, totalPages) {
    const container = document.getElementById("rules-pagination");
    if (!container) return;

    container.innerHTML = `
      <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
        <span>共 <strong>${totalCount}</strong> 条特征规则</span>
        <span>第 <strong>${this.rulesCurrentPage}</strong> / <strong>${totalPages}</strong> 页</span>
        <label style="display: inline-flex; align-items: center; gap: 4px; font-size: 12px; margin-bottom: 0;">
          每页显示:
          <select class="form-control form-control-sm" style="width: 80px; display: inline-block; padding: 2px 6px; height: 26px;" onchange="app.changeRulesPageSize(this.value)">
            <option value="15" ${this.rulesPageSize === 15 ? 'selected' : ''}>15 条</option>
            <option value="30" ${this.rulesPageSize === 30 ? 'selected' : ''}>30 条</option>
            <option value="50" ${this.rulesPageSize === 50 ? 'selected' : ''}>50 条</option>
            <option value="100" ${this.rulesPageSize === 100 ? 'selected' : ''}>100 条</option>
          </select>
        </label>
      </div>
      <div style="display: flex; gap: 6px;">
        <button class="btn btn-secondary btn-sm" ${this.rulesCurrentPage <= 1 ? 'disabled style="opacity:0.5; cursor:not-allowed;"' : ''} onclick="app.changeRulesPage(${this.rulesCurrentPage - 1})">◀ 上一页</button>
        <button class="btn btn-secondary btn-sm" ${this.rulesCurrentPage >= totalPages ? 'disabled style="opacity:0.5; cursor:not-allowed;"' : ''} onclick="app.changeRulesPage(${this.rulesCurrentPage + 1})">下一页 ▶</button>
      </div>
    `;
  },

  changeRulesPage(page) {
    this.rulesCurrentPage = page;
    this.renderRules();
  },

  changeRulesPageSize(size) {
    this.rulesPageSize = parseInt(size, 10) || 15;
    this.rulesCurrentPage = 1;
    this.renderRules();
  },

  toggleRuleDrawer(id) {
    const drawer = document.getElementById(`rule-drawer-${id}`);
    const icon = document.getElementById(`expand-icon-${id}`);
    const row = document.getElementById(`rule-row-${id}`);
    if (!drawer) return;
    const isHidden = drawer.style.display === "none";
    drawer.style.display = isHidden ? "table-row" : "none";
    if (row) row.classList.toggle("expanded", isHidden);
    if (icon) icon.textContent = isHidden ? "▼" : "▶";
  },

  addRuleMappingRow(key = "", val = "", group = "") {
    const list = document.getElementById("rule-mapping-list");
    if (!list) return;

    // 如果 key 自带分组前缀，如 "[code]0x15" 或 "[1]0x15"
    if (!group && typeof key === "string" && key.startsWith("[") && key.includes("]")) {
      const bEnd = key.indexOf("]");
      group = key.substring(1, bEnd).trim();
      key = key.substring(bEnd + 1).trim();
    }

    const row = document.createElement("div");
    row.className = "rule-mapping-row";
    row.style = "display: flex; gap: 6px; align-items: center;";
    row.innerHTML = `
      <input type="text" class="form-control form-control-sm rule-map-group" placeholder="分组(ALL或1/code)" value="${this.escape(group)}" style="width: 125px; font-size: 12px; font-family: monospace;" title="所属分组：填写正则捕获组编号(如 1, 2)或命名(如 code, status)；留空或 ALL 表示对所有组通用">
      <input type="text" class="form-control form-control-sm rule-map-key" placeholder="原值(如 0x15)" value="${this.escape(key)}" style="flex: 1; font-size: 12px; font-family: monospace;">
      <span style="color: var(--text-dim); font-size: 12px;">➔</span>
      <input type="text" class="form-control form-control-sm rule-map-val" placeholder="翻译结论(如 SCSI底层响应超时重置)" value="${this.escape(val)}" style="flex: 1.5; font-size: 12px;">
      <button type="button" class="btn btn-danger btn-xs" onclick="this.parentElement.remove()" style="padding: 2px 6px;">✕</button>
    `;
    list.appendChild(row);
  },

  getRuleLayerBadge(layer) {
    switch (layer) {
      case 1:
        return '<span class="badge" style="background: rgba(239, 68, 68, 0.15); color: #f87171; border: 1px solid rgba(239, 68, 68, 0.35); font-size: 10px;">L1 物理硬件层</span>';
      case 2:
        return '<span class="badge" style="background: rgba(249, 115, 22, 0.15); color: #fb923c; border: 1px solid rgba(249, 115, 22, 0.35); font-size: 10px;">L2 系统内核层</span>';
      case 3:
        return '<span class="badge" style="background: rgba(168, 85, 247, 0.15); color: #c084fc; border: 1px solid rgba(168, 85, 247, 0.35); font-size: 10px;">L3 持久化层</span>';
      case 4:
        return '<span class="badge" style="background: rgba(56, 189, 248, 0.15); color: #38bdf8; border: 1px solid rgba(56, 189, 248, 0.35); font-size: 10px;">L4 服务层</span>';
      case 5:
        return '<span class="badge" style="background: rgba(148, 163, 184, 0.15); color: #94a3b8; border: 1px solid rgba(148, 163, 184, 0.35); font-size: 10px;">L5 计算业务层</span>';
      default:
        return '<span class="badge badge-muted" style="font-size: 10px;">⚡ 自动推断</span>';
    }
  },

  openCreateRuleModal() {
    this.renderCategoryOptions();
    document.getElementById("rule-id").value = "";
    document.getElementById("rule-name").value = "";
    this.setCategorySelection('rule', (this.categories && this.categories.length > 0) ? this.categories[0].name : "Generic");
    document.getElementById("rule-severity").value = "FATAL";
    document.getElementById("rule-layer").value = "0";
    document.getElementById("rule-role").value = "origin";
    document.getElementById("rule-suppresses").value = "";
    const enabledEl = document.getElementById("rule-enabled");
    if (enabledEl) enabledEl.checked = true;
    document.getElementById("rule-pattern").value = "";
    document.getElementById("rule-is-regex").checked = true;
    document.getElementById("rule-file-path-pattern").value = "";
    document.getElementById("rule-desc").value = "";
    document.getElementById("rule-suggestion").value = "";

    const mappingList = document.getElementById("rule-mapping-list");
    if (mappingList) mappingList.innerHTML = "";

    this.openModal("modal-rule");
  },

  openEditRuleModal(id) {
    const r = this.rules.find(item => item.id === id);
    if (!r) return;
    this.renderCategoryOptions();
    document.getElementById("rule-id").value = r.id;
    document.getElementById("rule-name").value = r.name || "";
    this.setCategorySelection('rule', r.storage_type || "Generic");
    document.getElementById("rule-severity").value = r.severity || "CRITICAL";
    document.getElementById("rule-layer").value = (r.layer !== undefined && r.layer !== null) ? r.layer : "0";
    document.getElementById("rule-role").value = r.role || "origin";
    document.getElementById("rule-suppresses").value = (r.suppresses && Array.isArray(r.suppresses)) ? r.suppresses.join(", ") : "";
    const enabledEl = document.getElementById("rule-enabled");
    if (enabledEl) enabledEl.checked = r.enabled !== false;
    document.getElementById("rule-pattern").value = r.pattern || "";
    document.getElementById("rule-is-regex").checked = !!r.is_regex;
    document.getElementById("rule-file-path-pattern").value = r.file_path_pattern || "";
    document.getElementById("rule-desc").value = r.description || "";
    document.getElementById("rule-suggestion").value = r.suggestion || "";

    const mappingList = document.getElementById("rule-mapping-list");
    if (mappingList) {
      mappingList.innerHTML = "";
      if (r.value_mapping && typeof r.value_mapping === "object") {
        Object.entries(r.value_mapping).forEach(([k, v]) => {
          this.addRuleMappingRow(k, v);
        });
      }
    }

    this.openModal("modal-rule");
  },

  async submitRule() {
    const id = document.getElementById("rule-id").value.trim();
    const name = document.getElementById("rule-name").value.trim();
    const storageType = document.getElementById("rule-storage").value;
    const severity = document.getElementById("rule-severity").value;
    const layer = parseInt(document.getElementById("rule-layer").value, 10) || 0;
    const role = document.getElementById("rule-role").value || "origin";
    const suppressesRaw = document.getElementById("rule-suppresses").value.trim();
    const suppresses = suppressesRaw ? suppressesRaw.split(/[,;\s]+/).map(s => s.trim()).filter(Boolean) : [];
    const enabled = document.getElementById("rule-enabled") ? document.getElementById("rule-enabled").checked : true;
    const pattern = document.getElementById("rule-pattern").value.trim();
    const isRegex = document.getElementById("rule-is-regex").checked;
    const filePathPattern = document.getElementById("rule-file-path-pattern").value.trim();
    const desc = document.getElementById("rule-desc").value.trim();
    const sugg = document.getElementById("rule-suggestion").value.trim();

    if (!name || !pattern) {
      alert("规则名称与匹配表达式不能为空");
      return;
    }

    // 重复规则拦截校验
    if (this.rules && Array.isArray(this.rules)) {
      const lowerName = name.toLowerCase();
      const dupName = this.rules.find(r => r.id !== id && (r.name || "").trim().toLowerCase() === lowerName);
      if (dupName) {
        alert(`已存在相同名称的规则: ${dupName.name}`);
        return;
      }
      const dupSig = this.rules.find(r =>
        r.id !== id &&
        (r.pattern || "").trim() === pattern &&
        this.isSameCategorySet(r.storage_type || "Generic", storageType) &&
        ((r.file_path_pattern || "").trim() === filePathPattern)
      );
      if (dupSig) {
        alert(`已存在相同匹配特征与作用范围的规则: ${dupSig.name}`);
        return;
      }
    }

    // 收集 ValueMapping
    const mapping = {};
    document.querySelectorAll("#rule-mapping-list .rule-mapping-row").forEach(row => {
      const group = row.querySelector(".rule-map-group")?.value?.trim();
      const k = row.querySelector(".rule-map-key")?.value?.trim();
      const v = row.querySelector(".rule-map-val")?.value?.trim();
      if (k && v) {
        if (group && group.toUpperCase() !== "ALL" && group !== "*") {
          mapping[`[${group}]${k}`] = v;
        } else {
          mapping[k] = v;
        }
      }
    });

    try {
      const payload = {
        name,
        storage_type: storageType,
        layer,
        role,
        suppresses,
        severity,
        pattern,
        is_regex: isRegex,
        file_path_pattern: filePathPattern,
        description: desc,
        value_mapping: mapping,
        suggestion: sugg,
        enabled,
      };

      const url = id ? `/api/rules/${id}` : "/api/rules";
      const method = id ? "PUT" : "POST";
      const res = await this.api(url, method, payload);
      if (!res.ok) throw new Error(await res.text());
      this.closeModal("modal-rule");
      this.loadRules();
    } catch (e) {
      alert("保存规则失败: " + e.message);
    }
  },

  async toggleRuleEnabled(id, enabled) {
    const r = this.rules.find(x => x.id === id);
    if (!r) return;
    try {
      const res = await this.api(`/api/rules/${id}`, "PATCH", { enabled: !!enabled });
      if (!res.ok) {
        const payload = { ...r, enabled: !!enabled };
        const putRes = await this.api(`/api/rules/${id}`, "PUT", payload);
        if (!putRes.ok) throw new Error(await putRes.text());
      }
      r.enabled = !!enabled;
      this.renderRules();
    } catch (e) {
      alert("切换规则启用状态失败: " + e.message);
    }
  },

  async deleteRule(id) {
    const ok = await this.confirmModal({
      title: "删除故障规则",
      message: `确定要删除该故障特征规则吗？<br><code style="color: #f87171;">规则ID: ${this.escape(id)}</code>`,
      description: "⚠️ 警告：删除后系统将不再自动匹配并报警此故障特征！",
      type: "danger",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    await this.api(`/api/rules/${id}`, "DELETE");
    this.toastSuccess("故障特征规则已成功删除！");
    this.loadRules();
  },

  async exportRules(format = 'csv') {
    try {
      const url = format === 'json' ? "/api/rules/export?format=json" : "/api/rules/export";
      const res = await this.api(url);
      if (!res.ok) {
        const text = await res.text();
        alert("导出规则失败: " + (text || res.statusText));
        return;
      }
      const blob = await res.blob();
      const disposition = res.headers.get("Content-Disposition") || "";
      let filename = format === 'json' ? "fault_rules.json" : "fault_rules.csv";
      const match = disposition.match(/filename="?([^";]+)"?/);
      if (match && match[1]) {
        filename = match[1];
      }
      const blobUrl = window.URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.style.display = "none";
      a.href = blobUrl;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      window.URL.revokeObjectURL(blobUrl);
      document.body.removeChild(a);
    } catch (e) {
      const tokenParam = this.token ? `?token=${encodeURIComponent(this.token)}` : "";
      const query = format === 'json' ? (tokenParam ? `${tokenParam}&format=json` : "?format=json") : tokenParam;
      window.location.href = `/api/rules/export${query}`;
    }
  },

  toggleRuleExportMenu(event) {
    if (event) {
      event.preventDefault();
      event.stopPropagation();
    }
    const menu = document.getElementById("rule-export-menu");
    if (!menu) return;
    const isShown = menu.style.display === "block";
    menu.style.display = isShown ? "none" : "block";
  },

  closeRuleExportMenu() {
    const menu = document.getElementById("rule-export-menu");
    if (menu) menu.style.display = "none";
  },

  exportRulesTemplate() {
    this.exportRules('csv');
  },

  triggerImportRules() {
    const input = document.getElementById("input-import-rules");
    if (input) input.click();
  },

  async handleImportRulesFile(event) {
    const file = event.target.files && event.target.files[0];
    if (!file) return;
    const formData = new FormData();
    formData.append("file", file);

    try {
      const res = await this.api("/api/rules/import", "POST", formData);
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      const msg = `规则导入完成！新增 ${data.added || 0} 条，更新 ${data.updated || 0} 条，去重跳过 ${data.skipped || 0} 条规则`;
      if (typeof this.toastSuccess === 'function') {
        this.toastSuccess(msg);
      } else {
        alert("✔ " + msg);
      }
      this.loadRules();
    } catch (e) {
      alert("导入规则失败: " + e.message);
    } finally {
      event.target.value = "";
    }
  },

  async resetDefaultRules() {
    const ok = await this.confirmModal({
      title: "恢复预设规则库",
      message: "确定要恢复系统内置的通用分布式故障预设规则库吗？",
      description: "系统将自动补齐缺失的官方通用规则，已有同名自定义规则将得到妥善保留与合并更新。",
      type: "warning",
      confirmText: "确认恢复",
      cancelText: "取消"
    });
    if (!ok) return;

    await this.api("/api/rules/reset-defaults", "POST");
    this.toastSuccess("系统内置规则库已成功恢复！");
    this.loadRules();
  },

  // ================= 误报过滤规则独立页面管理 =================

  onNoiseSearchInput(q) {
    this.noiseSearchQuery = (q || "").trim();
    this.noiseCurrentPage = 1;
    this.renderNoisePageRules();
  },

  async loadNoiseRules() {
    try {
      const res = await this.api("/api/ai/noise");
      if (res.ok) {
        const rules = await res.json();
        this.cachedNoiseRules = Array.isArray(rules) ? rules : [];
        if (this._currentKnowledgeData) {
          this._currentKnowledgeData.noise_rules = this.cachedNoiseRules;
        }
        this.renderNoisePageRules();
        this.updateKnowledgeBadges();
      }
    } catch (e) {
      console.error("加载误报规则失败:", e);
    }
  },

  renderNoisePageRules() {
    const countEl = document.getElementById("subtab-noise-count");
    if (countEl) countEl.innerText = (this.cachedNoiseRules || []).length;

    const tbody = document.querySelector("#table-noise-page tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    let list = this.cachedNoiseRules || [];
    if (this.noiseSearchQuery) {
      const q = this.noiseSearchQuery.toLowerCase();
      list = list.filter(r => {
        return (r.pattern && r.pattern.toLowerCase().includes(q)) ||
               (r.file_path_pattern && r.file_path_pattern.toLowerCase().includes(q)) ||
               (r.reason && r.reason.toLowerCase().includes(q)) ||
               (r.match_type && r.match_type.toLowerCase().includes(q)) ||
               (r.storage_type && r.storage_type.toLowerCase().includes(q));
      });
    }

    const totalCount = list.length;
    const rulesCountEl = document.getElementById("noise-rules-count");
    if (rulesCountEl) rulesCountEl.innerText = (this.cachedNoiseRules || []).length;
    if (typeof this.loadNoiseProposals === "function") {
      this.loadNoiseProposals();
    }

    // 更新消噪白名单顶部 Stats Grid 指标
    const noiseCount = (this.cachedNoiseRules || []).length;
    const activeCount = (this.cachedNoiseRules || []).filter(r => r.enabled !== false).length;
    const pendingCount = (this.noiseProposals || []).filter(p => p.status === 'pending').length;
    const elNoiseActive = document.getElementById("stat-noise-active");
    if (elNoiseActive) {
      if (activeCount === noiseCount) {
        elNoiseActive.innerText = String(noiseCount);
      } else {
        elNoiseActive.innerHTML = `<span style="color: ${activeCount > 0 ? '#10b981' : '#f87171'}; font-weight: 700;">${activeCount}</span> <span style="font-size: 13px; color: var(--text-dim); font-weight: normal;">/ ${noiseCount}</span>`;
      }
    }
    const elNoisePending = document.getElementById("stat-noise-pending");
    if (elNoisePending) elNoisePending.innerText = pendingCount;
    const elNoiseEngines = document.getElementById("stat-noise-engines");
    if (elNoiseEngines) elNoiseEngines.innerText = "5 级引擎";

    // 联动一键切换按钮状态与提示
    const btnEnableAll = document.getElementById("btn-noise-enable-all");
    const btnDisableAll = document.getElementById("btn-noise-disable-all");
    if (btnEnableAll) {
      btnEnableAll.title = `一键启用全部误报规则 (当前已启用 ${activeCount}/${noiseCount} 条)`;
    }
    if (btnDisableAll) {
      btnDisableAll.title = `一键禁用全部误报规则 (当前已启用 ${activeCount}/${noiseCount} 条)`;
    }

    const totalPages = Math.max(1, Math.ceil(totalCount / this.noisePageSize));
    if (this.noiseCurrentPage > totalPages) this.noiseCurrentPage = totalPages;
    if (this.noiseCurrentPage < 1) this.noiseCurrentPage = 1;

    const start = (this.noiseCurrentPage - 1) * this.noisePageSize;
    const pagedList = list.slice(start, start + this.noisePageSize);

    if (pagedList.length === 0) {
      tbody.innerHTML = `<tr><td colspan="7" style="text-align: center; color: var(--text-dim); padding: 30px;">未检索到匹配的误报过滤规则</td></tr>`;
    } else {
      pagedList.forEach(r => {
        const tr = document.createElement("tr");
        const mType = (r.match_type || 'exact').toLowerCase();
        let badgeHtml = '<span class="badge badge-success" style="font-size:10px;">exact O(1)</span>';
        if (mType === 'template') badgeHtml = '<span class="badge" style="font-size:10px; background: rgba(14,165,233,0.18); color: #38bdf8; border: 1px solid rgba(14,165,233,0.35);">template &lt;*&gt;</span>';
        else if (mType === 'normalized') badgeHtml = '<span class="badge badge-primary" style="font-size:10px;">norm O(1)</span>';
        else if (mType === 'contains') badgeHtml = '<span class="badge badge-warning" style="font-size:10px;">contains</span>';
        else if (mType === 'prefix') badgeHtml = '<span class="badge badge-info" style="font-size:10px;">prefix</span>';
        else if (mType === 'regex') badgeHtml = '<span class="badge badge-secondary" style="font-size:10px;">regex</span>';

        const fileScope = (r.file_path_pattern && r.file_path_pattern.trim())
          ? `<code style="font-size: 11px; color: #60a5fa;" title="${this.escape(r.file_path_pattern)}">${this.escape(r.file_path_pattern)}</code>`
          : `<span style="color: var(--text-dim); font-size: 11px;">&lt;全局免检&gt;</span>`;

        tr.innerHTML = `
          <td>
            ${badgeHtml}
            <div style="font-size: 10px; color: var(--text-dim); margin-top: 3px; font-family: monospace;">${this.escape(r.id || '')}</div>
          </td>
          <td>
            <div style="max-height: 48px; overflow: hidden; text-overflow: ellipsis; white-space: pre-wrap; font-family: monospace; font-size: 11px; color: #f87171;" title="${this.escape(r.pattern)}">${this.escape(r.pattern)}</div>
          </td>
          <td>${fileScope}</td>
          <td style="font-size: 12px; color: var(--text-muted);">${this.escape(r.reason)}</td>
          <td>${this.splitCategories(r.storage_type || 'ALL').map(c => `<span class="badge ${c.toUpperCase() === 'ALL' ? 'badge-primary' : 'badge-muted'}" style="margin: 1px 2px;">${this.escape(c)}</span>`).join("")}</td>
          <td>
            <span data-config-permission="noise:add" class="badge ${r.enabled !== false ? 'badge-success' : 'badge-danger'}" style="font-size:10px; ${(this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add'))) ? 'cursor:pointer;' : 'cursor:default;'}" onclick="${(this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add'))) ? `app.toggleNoiseRuleEnabled('${this.escape(r.id || '')}', ${r.enabled === false})` : ''}" title="${(this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add'))) ? '点击切换启用状态' : '当前用户无修改权限'}">
              ${r.enabled !== false ? '已启用' : '已禁用'}
            </span>
          </td>
          <td>
            <div style="display: flex; gap: 4px;">
              ${(this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add'))) ? `<button class="btn btn-secondary btn-xs" onclick="app.openEditNoiseModalById('${this.escape(r.id || '')}')">编辑</button>` : ''}
              ${(this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:delete'))) ? `<button class="btn btn-danger btn-xs" onclick="app.deleteNoiseRuleById('${this.escape(r.id || '')}')">删除</button>` : ''}
              ${!(this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && (this.hasPermission('noise:add') || this.hasPermission('noise:delete')))) ? `<span style="font-size: 11px; color: var(--text-dim);">只读</span>` : ''}
            </div>
          </td>
        `;
        tbody.appendChild(tr);
      });
    }

    this.renderNoisePagination(totalCount, totalPages);
  },

  renderNoisePagination(totalCount, totalPages) {
    const container = document.getElementById("noise-pagination");
    if (!container) return;

    container.innerHTML = `
      <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
        <span>共 <strong>${totalCount}</strong> 条误报抑制规则</span>
        <span>第 <strong>${this.noiseCurrentPage}</strong> / <strong>${totalPages}</strong> 页</span>
        <label style="display: inline-flex; align-items: center; gap: 4px; font-size: 12px; margin-bottom: 0;">
          每页显示:
          <select class="form-control form-control-sm" style="width: 80px; display: inline-block; padding: 2px 6px; height: 26px;" onchange="app.changeNoisePageSize(this.value)">
            <option value="15" ${this.noisePageSize === 15 ? 'selected' : ''}>15 条</option>
            <option value="30" ${this.noisePageSize === 30 ? 'selected' : ''}>30 条</option>
            <option value="50" ${this.noisePageSize === 50 ? 'selected' : ''}>50 条</option>
            <option value="100" ${this.noisePageSize === 100 ? 'selected' : ''}>100 条</option>
          </select>
        </label>
      </div>
      <div style="display: flex; gap: 6px;">
        <button class="btn btn-secondary btn-sm" ${this.noiseCurrentPage <= 1 ? 'disabled style="opacity:0.5; cursor:not-allowed;"' : ''} onclick="app.changeNoisePage(${this.noiseCurrentPage - 1})">◀ 上一页</button>
        <button class="btn btn-secondary btn-sm" ${this.noiseCurrentPage >= totalPages ? 'disabled style="opacity:0.5; cursor:not-allowed;"' : ''} onclick="app.changeNoisePage(${this.noiseCurrentPage + 1})">下一页 ▶</button>
      </div>
    `;
  },

  changeNoisePage(page) {
    this.noiseCurrentPage = page;
    this.renderNoisePageRules();
  },

  changeNoisePageSize(size) {
    this.noisePageSize = parseInt(size, 10) || 15;
    this.noiseCurrentPage = 1;
    this.renderNoisePageRules();
  },

  openEditNoiseModalById(id) {
    const r = this.cachedNoiseRules.find(item => item.id === id);
    if (!r) return;
    const titleEl = document.getElementById("modal-noise-edit-title");
    if (titleEl) titleEl.textContent = `编辑误报抑制规则 (${r.id || '未知ID'})`;
    const idEl = document.getElementById("noise-edit-id");
    if (idEl) idEl.value = r.id || "";
    const matchTypeEl = document.getElementById("noise-edit-match-type");
    if (matchTypeEl) matchTypeEl.value = r.match_type || "exact";
    const fileEl = document.getElementById("noise-edit-filepath");
    if (fileEl) fileEl.value = r.file_path_pattern || "";
    const patternEl = document.getElementById("noise-edit-pattern");
    if (patternEl) patternEl.value = r.pattern || "";
    this.setCategorySelection('noise', r.storage_type || "ALL");
    const reasonEl = document.getElementById("noise-edit-reason");
    if (reasonEl) reasonEl.value = r.reason || "";
    const enabledEl = document.getElementById("noise-edit-enabled");
    if (enabledEl) enabledEl.checked = r.enabled !== false;

    // 权限检测与提示横幅
    const canDirect = (this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add')));
    const noticeEl = document.getElementById("noise-edit-perm-notice");
    const saveBtn = document.getElementById("btn-save-noise-rule");
    if (noticeEl) {
      if (canDirect) {
        noticeEl.innerHTML = `<div style="padding: 8px 12px; background: rgba(16, 185, 129, 0.12); border: 1px solid rgba(16, 185, 129, 0.3); border-radius: 6px; color: #10b981; display: flex; align-items: center; gap: 8px;">
          <span>🛡️</span>
          <span><strong>直接修改权限：</strong>正在编辑已生效规则，保存后将直接更新生产规则库并热加载生效。</span>
        </div>`;
      } else {
        noticeEl.innerHTML = `<div style="padding: 8px 12px; background: rgba(239, 68, 68, 0.12); border: 1px solid rgba(239, 68, 68, 0.3); border-radius: 6px; color: #ef4444; display: flex; align-items: center; gap: 8px;">
          <span>⚠️</span>
          <span><strong>无直接修改权限：</strong>您无权直接修改已生效规则。请联系管理员，或在单文件分析中提报新的屏蔽申请。</span>
        </div>`;
      }
    }
    if (saveBtn) {
      saveBtn.disabled = !canDirect;
      saveBtn.textContent = canDirect ? "保存修改" : "无权限修改";
    }

    this.onNoiseMatchTypeChange();
    this.openModal("modal-ai-noise-edit");
  },

  async deleteNoiseRuleById(id) {
    const canDelete = this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:delete'));
    if (!canDelete) {
      alert("您没有删除生产误报规则的权限 (需要 noise:delete 或管理员权限)");
      return;
    }
    if (!id) return;
    const ok = await this.confirmModal({
      title: "删除误报抑制规则",
      message: `确定要删除该误报抑制规则吗？<br><code style="color: #f87171; font-weight: 600;">ID: ${this.escape(id)}</code>`,
      description: "⚠️ 警告：删除后此特征将立即重新参与系统故障诊断与突变告警，不再享有白名单免除！",
      type: "danger",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/ai/noise?id=${encodeURIComponent(id)}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      this.toastSuccess("误报抑制规则已成功删除！");
      this.loadNoiseRules();
    } catch (e) {
      alert("删除误报规则失败: " + e.message);
    }
  },

  async toggleNoiseRuleEnabled(id, enabled) {
    const canEdit = this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add'));
    if (!canEdit) {
      alert("您没有修改生产误报规则的权限 (需要 noise:add 或管理员权限)");
      return;
    }
    const r = this.cachedNoiseRules.find(item => item.id === id);
    if (!r) return;
    try {
      const payload = {
        id: r.id,
        match_type: r.match_type || "exact",
        pattern: r.pattern,
        file_path_pattern: r.file_path_pattern || "",
        storage_type: r.storage_type || "ALL",
        reason: r.reason || "",
        enabled: enabled,
      };
      const res = await this.api("/api/ai/noise", "POST", payload);
      if (!res.ok) throw new Error(await res.text());
      this.loadNoiseRules();
    } catch (e) {
      alert("更新状态失败: " + e.message);
    }
  },

  async toggleAllNoiseRules(enabled) {
    const canEdit = this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add'));
    if (!canEdit) {
      alert("您没有修改生产误报规则的权限 (需要 noise:add 或管理员权限)");
      return;
    }

    const rules = this.cachedNoiseRules || [];
    if (rules.length === 0) {
      if (typeof this.toastWarning === "function") {
        this.toastWarning("当前暂无可操作的误报消噪白名单规则");
      } else {
        alert("当前暂无可操作的误报消噪白名单规则");
      }
      return;
    }

    const activeCount = rules.filter(r => r.enabled !== false).length;
    const disabledCount = rules.length - activeCount;

    if (enabled && disabledCount === 0) {
      if (typeof this.toastSuccess === "function") {
        this.toastSuccess("当前所有误报规则均已处于启用状态！");
      } else {
        alert("当前所有误报规则均已处于启用状态！");
      }
      return;
    }
    if (!enabled && activeCount === 0) {
      if (typeof this.toastWarning === "function") {
        this.toastWarning("当前所有误报规则均已处于禁用状态！");
      } else {
        alert("当前所有误报规则均已处于禁用状态！");
      }
      return;
    }

    let ok = false;
    if (enabled) {
      ok = await this.confirmModal({
        title: "一键启用所有误报消噪规则",
        message: `确定要一键启用全部 <b>${rules.length}</b> 条误报消噪白名单规则吗？<br><span style="font-size: 12px; color: var(--text-dim);">(当前已启用 ${activeCount} 条，待启用 ${disabledCount} 条)</span>`,
        description: "启用后，所有白名单特征将在日志扫描、故障诊断与 AI 根因推演中立即生效，自动消噪过滤已知良性信息。",
        type: "info",
        confirmText: "确认全部启用",
        cancelText: "取消"
      });
    } else {
      ok = await this.confirmModal({
        title: "一键禁用所有误报消噪规则",
        message: `确定要一键禁用全部 <b>${rules.length}</b> 条误报消噪白名单规则吗？<br><span style="font-size: 12px; color: #f87171;">(当前生效的 ${activeCount} 条规则将全部停用)</span>`,
        description: "⚠️ 警告：禁用后所有白名单规则将暂时停止消噪，对应日志将被当作潜在异常重新参与检测与告警！",
        type: "danger",
        confirmText: "确认全部禁用",
        cancelText: "取消"
      });
    }

    if (!ok) return;

    try {
      const res = await this.api("/api/ai/noise/toggle-all", "POST", { enabled: enabled });
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      this.toastSuccess(data.message || (enabled ? "已成功启用所有误报规则！" : "已成功禁用所有误报规则！"));
      await this.loadNoiseRules();
    } catch (e) {
      alert("批量切换误报规则状态失败: " + e.message);
    }
  },

  importNoiseRules(event) {
    this.handleNoiseFileImport(event);
  },

  // ================= 误报规则审核工单与提报管理 =================

  currentNoiseTab: "rules",
  cachedNoiseProposals: [],

  switchNoiseTab(tab) {
    this.currentNoiseTab = tab;
    const btnRules = document.getElementById("tab-btn-noise-rules") || document.getElementById("btn-noise-tab-rules");
    const btnPending = document.getElementById("tab-btn-noise-proposals") || document.getElementById("btn-noise-tab-pending");
    const btnMy = document.getElementById("tab-btn-noise-my") || document.getElementById("btn-noise-tab-my");

    const isRulesTab = tab === "rules";
    const isPendingTab = tab === "proposals" || tab === "pending";
    const isMyTab = tab === "my-proposals" || tab === "my";

    if (btnRules) {
      btnRules.className = isRulesTab ? "btn btn-sm btn-primary" : "btn btn-sm btn-secondary";
    }
    if (btnPending) {
      btnPending.className = isPendingTab ? "btn btn-sm btn-primary" : "btn btn-sm btn-secondary";
    }
    if (btnMy) {
      btnMy.className = isMyTab ? "btn btn-sm btn-primary" : "btn btn-sm btn-secondary";
    }

    const rulesView = document.getElementById("noise-rules-view");
    const proposalsView = document.getElementById("noise-proposals-view");
    const tipEl = document.getElementById("noise-proposals-tip");

    const canEditNoise = this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add'));
    const btnEnableAll = document.getElementById("btn-noise-enable-all");
    const btnDisableAll = document.getElementById("btn-noise-disable-all");
    const btnImport = document.getElementById("btn-noise-import");
    const btnExport = document.getElementById("btn-noise-export");

    if (isRulesTab) {
      if (rulesView) rulesView.style.display = "block";
      if (proposalsView) proposalsView.style.display = "none";
      if (btnEnableAll) btnEnableAll.style.display = canEditNoise ? "inline-block" : "none";
      if (btnDisableAll) btnDisableAll.style.display = canEditNoise ? "inline-block" : "none";
      if (btnImport) btnImport.style.display = (this.hasPermission("noise:add")) ? "inline-block" : "none";
      if (btnExport) btnExport.style.display = "inline-block";
    } else {
      if (rulesView) rulesView.style.display = "none";
      if (proposalsView) proposalsView.style.display = "block";
      if (btnEnableAll) btnEnableAll.style.display = "none";
      if (btnDisableAll) btnDisableAll.style.display = "none";
      if (btnImport) btnImport.style.display = "none";
      if (btnExport) btnExport.style.display = "none";
      if (tipEl) {
        if (isPendingTab) {
          tipEl.innerText = "⏳ 待审核提案列表：由研发或运维工程师提报，需由系统管理员或审核员核准后注入生产规则库。";
        } else {
          tipEl.innerText = "📝 我的提报记录：展示您当前提交的全部误报屏蔽提案及其审核流转状态。";
        }
      }
      this.renderNoiseProposals();
    }
  },

  async loadNoiseProposals() {
    try {
      const res = await this.api("/api/ai/noise/proposals");
      if (res.ok) {
        this.cachedNoiseProposals = (await res.json()) || [];
        this.updateNoiseProposalBadges();
        if (this.currentNoiseTab !== "rules") {
          this.renderNoiseProposals();
        }
      }
    } catch (e) {
      console.warn("加载误报审核提案失败:", e);
    }
  },

  updateNoiseProposalBadges() {
    const list = this.cachedNoiseProposals || [];
    const pendingList = list.filter(p => p.status === "pending");
    const badgeEl = document.getElementById("noise-pending-badge");
    if (badgeEl) {
      badgeEl.innerText = pendingList.length;
      badgeEl.style.display = pendingList.length > 0 ? "inline-block" : "none";
    }
    const myCountEl = document.getElementById("noise-my-count");
    if (myCountEl) {
      const myCount = list.filter(p => p.submitted_by === this.currentUser?.username).length;
      myCountEl.innerText = myCount;
    }
  },

  async refreshNoiseProposals() {
    await this.loadNoiseProposals();
    if (typeof this.showToast === "function") {
      this.showToast("提案列表已刷新", "info");
    }
  },

  renderNoiseProposals() {
    const tbody = document.querySelector("#table-noise-proposals tbody");
    if (!tbody) return;

    const list = this.cachedNoiseProposals || [];
    let filtered = list;

    if (this.currentNoiseTab === "pending") {
      filtered = filtered.filter(p => p.status === "pending");
    } else if (this.currentNoiseTab === "my") {
      filtered = filtered.filter(p => p.submitted_by === this.currentUser?.username);
    }

    // 搜索过滤
    const searchInput = document.getElementById("noise-search");
    const q = (searchInput ? searchInput.value : "").trim().toLowerCase();
    if (q) {
      filtered = filtered.filter(p => {
        const r = p.rule || {};
        return (r.pattern && r.pattern.toLowerCase().includes(q)) ||
               (r.file_path_pattern && r.file_path_pattern.toLowerCase().includes(q)) ||
               (r.reason && r.reason.toLowerCase().includes(q)) ||
               (p.submitted_by && p.submitted_by.toLowerCase().includes(q)) ||
               (p.review_comment && p.review_comment.toLowerCase().includes(q));
      });
    }

    if (filtered.length === 0) {
      tbody.innerHTML = `<tr><td colspan="9" style="text-align: center; color: var(--text-dim); padding: 30px;">暂无匹配的误报审核提案</td></tr>`;
      return;
    }

    tbody.innerHTML = "";
    const isAdmin = this.currentUser?.role === "admin";
    const canReview = isAdmin || (typeof this.hasPermission === "function" && this.hasPermission("noise:review"));

    filtered.forEach(p => {
      const r = p.rule || {};
      const tr = document.createElement("tr");

      // 状态标签
      let statusHtml = '<span class="badge badge-warning">待审核</span>';
      if (p.status === "approved") {
        statusHtml = '<span class="badge badge-success">已通过生效</span>';
      } else if (p.status === "rejected") {
        statusHtml = '<span class="badge badge-danger">已驳回</span>';
      }

      // 匹配类型
      const mType = (r.match_type || 'exact').toLowerCase();
      let badgeHtml = '<span class="badge badge-success" style="font-size:10px;">exact O(1)</span>';
      if (mType === 'template') badgeHtml = '<span class="badge" style="font-size:10px; background: rgba(14,165,233,0.18); color: #38bdf8; border: 1px solid rgba(14,165,233,0.35);">template &lt;*&gt;</span>';
      else if (mType === 'normalized') badgeHtml = '<span class="badge badge-primary" style="font-size:10px;">norm O(1)</span>';
      else if (mType === 'contains') badgeHtml = '<span class="badge badge-warning" style="font-size:10px;">contains</span>';
      else if (mType === 'prefix') badgeHtml = '<span class="badge badge-info" style="font-size:10px;">prefix</span>';
      else if (mType === 'regex') badgeHtml = '<span class="badge badge-secondary" style="font-size:10px;">regex</span>';

      // 作用文件
      const fileScope = (r.file_path_pattern && r.file_path_pattern.trim())
        ? `<code style="font-size: 11px; color: #60a5fa;" title="${this.escape(r.file_path_pattern)}">${this.escape(r.file_path_pattern)}</code>`
        : `<span style="color: var(--text-dim); font-size: 11px;">&lt;全局免检&gt;</span>`;

      // 适用组件
      const storageHtml = this.splitCategories(r.storage_type || 'ALL').map(c => `<span class="badge ${c.toUpperCase() === 'ALL' ? 'badge-primary' : 'badge-muted'}" style="margin: 1px 2px;">${this.escape(c)}</span>`).join("");

      // 原因与审核批注
      let reasonDetail = `<div><strong>原因:</strong> ${this.escape(r.reason || '无')}</div>`;
      if (p.review_comment) {
        reasonDetail += `<div style="margin-top: 3px; color: ${p.status === 'approved' ? '#34d399' : '#f87171'}; font-size: 11px;"><strong>批注:</strong> ${this.escape(p.review_comment)}</div>`;
      }

      // 时间格式化
      const timeStr = p.created_at ? new Date(p.created_at).toLocaleString() : '-';

      // 提报人
      const submitterHtml = `<div><strong>${this.escape(p.submitted_by || '匿名')}</strong></div><div style="font-size: 10px; color: var(--text-dim);">${this.escape(p.submitter_role || '')}</div>`;

      // 操作按钮
      let actionsHtml = `<div style="display: flex; gap: 4px; flex-wrap: wrap;">`;
      if (p.status === "pending" && canReview) {
        actionsHtml += `<button class="btn btn-success btn-xs" onclick="app.openNoiseReviewModal('${this.escape(p.id)}', 'approve')">批准</button>`;
        actionsHtml += `<button class="btn btn-danger btn-xs" onclick="app.openNoiseReviewModal('${this.escape(p.id)}', 'reject')">驳回</button>`;
      }
      const canDeleteProposal = isAdmin || (this.currentUser?.username === p.submitted_by && p.status !== "approved");
      if (canDeleteProposal) {
        actionsHtml += `<button class="btn btn-secondary btn-xs" onclick="app.deleteNoiseProposal('${this.escape(p.id)}')">删除</button>`;
      }
      actionsHtml += `</div>`;

      tr.innerHTML = `
        <td>${statusHtml}</td>
        <td>${submitterHtml}</td>
        <td>
          <div style="max-height: 48px; overflow: hidden; text-overflow: ellipsis; white-space: pre-wrap; font-family: monospace; font-size: 11px; color: #f87171;" title="${this.escape(r.pattern || '')}">${this.escape(r.pattern || '')}</div>
        </td>
        <td>${badgeHtml}</td>
        <td>${fileScope}</td>
        <td>${storageHtml}</td>
        <td style="font-size: 12px; color: var(--text-muted);">${reasonDetail}</td>
        <td style="font-size: 11px; color: var(--text-dim);">${timeStr}</td>
        <td>${actionsHtml}</td>
      `;
      tbody.appendChild(tr);
    });
  },

  openNoiseReviewModal(id, action) {
    const p = (this.cachedNoiseProposals || []).find(item => item.id === id);
    if (!p) return;

    const r = p.rule || {};
    const idEl = document.getElementById("noise-review-id");
    const actionEl = document.getElementById("noise-review-action");
    const titleEl = document.getElementById("noise-review-modal-title");
    const summaryEl = document.getElementById("noise-review-summary");
    const commentEl = document.getElementById("noise-review-comment");
    const btnSubmit = document.getElementById("btn-submit-noise-review");

    if (idEl) idEl.value = id;
    if (actionEl) actionEl.value = action;
    if (commentEl) commentEl.value = "";

    const isApprove = action === "approve";
    if (titleEl) {
      titleEl.innerHTML = isApprove ? "✅ 批准误报抑制提案" : "❌ 驳回误报抑制提案";
    }
    if (btnSubmit) {
      btnSubmit.textContent = isApprove ? "确认批准并生效" : "确认驳回申请";
      btnSubmit.className = isApprove ? "btn btn-success btn-sm" : "btn btn-danger btn-sm";
    }

    if (summaryEl) {
      summaryEl.innerHTML = `
        <div style="margin-bottom: 4px;"><strong>提报人：</strong>${this.escape(p.submitted_by || '')} (${this.escape(p.submitter_role || '')})</div>
        <div style="margin-bottom: 4px;"><strong>作用文件：</strong>${this.escape(r.file_path_pattern || '<全局免检>')}</div>
        <div style="margin-bottom: 4px;"><strong>适用服务：</strong>${this.escape(r.storage_type || 'ALL')}</div>
        <div style="margin-bottom: 4px;"><strong>提报理由：</strong>${this.escape(r.reason || '无')}</div>
        <div style="margin-top: 6px; padding: 6px; background: rgba(0,0,0,0.3); border-radius: 4px; font-family: monospace; font-size: 11px; color: #f87171; word-break: break-all;">
          ${this.escape(r.pattern || '')}
        </div>
      `;
    }

    this.openModal("modal-noise-review-action");
  },

  async confirmNoiseReview() {
    const id = document.getElementById("noise-review-id")?.value;
    const action = document.getElementById("noise-review-action")?.value;
    const comment = document.getElementById("noise-review-comment")?.value.trim();

    if (!id || !action) return;

    const btn = document.getElementById("btn-submit-noise-review");
    if (btn) btn.disabled = true;

    try {
      const res = await this.api("/api/ai/noise/proposals/review", "POST", {
        id,
        action,
        comment
      });
      if (!res.ok) throw new Error(await res.text());

      const data = await res.json();
      this.closeModal("modal-noise-review-action");

      // 刷新规则列表与提案列表
      await this.loadNoiseProposals();
      if (action === "approve") {
        await this.loadNoiseRules();
      }

      if (typeof this.showToast === "function") {
        this.showToast(data.message || (action === "approve" ? "提案已批准并立即生效！" : "提案已成功驳回"), "success");
      } else {
        alert(data.message || "审核操作成功！");
      }
    } catch (e) {
      alert("审核提交失败: " + e.message);
    } finally {
      if (btn) btn.disabled = false;
    }
  },

  async deleteNoiseProposal(id) {
    if (!id) return;
    const ok = await this.confirmModal({
      title: "删除提案记录",
      message: "确定要删除该误报审核提案记录吗？",
      description: "删除后该条待审或历史审核提案记录将被永久移除。",
      type: "warning",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/ai/noise/proposals?id=${encodeURIComponent(id)}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      await this.loadNoiseProposals();
      this.toastSuccess("提案记录已删除！");
    } catch (e) {
      alert("删除提案失败: " + e.message);
    }
  },

  // ================= 预处理与模式泛化定制规则管理 =================

  async loadPreprocessRules() {
    try {
      const res = await this.api("/api/preprocess/rules");
      if (res.ok) {
        this.preprocessRules = await res.json();
        this.renderPreprocessRules();
      }
    } catch (e) {
      console.error("加载预处理规则失败:", e);
    }
  },

  renderPreprocessRules() {
    const countEl = document.getElementById("subtab-preprocess-count");
    if (countEl) countEl.innerText = (this.preprocessRules || []).length;

    const tbody = document.querySelector("#table-preprocess-rules tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    if (!this.preprocessRules || this.preprocessRules.length === 0) {
      tbody.innerHTML = `<tr><td colspan="8" style="text-align: center; color: var(--text-dim); padding: 20px;">暂无自定义预处理规则，点击右上角“添加预处理规则”创建</td></tr>`;
      return;
    }

    this.preprocessRules.forEach(r => {
      const tr = document.createElement("tr");
      const isMask = r.type === "mask";
      const typeBadge = isMask
        ? `<span class="badge badge-info" style="font-size: 11px;">🎭 变量掩码 (mask)</span>`
        : `<span class="badge badge-warning" style="font-size: 11px;">🏷️ 级别重映射 (level_mapping)</span>`;

      let targetHtml = "";
      if (isMask) {
        targetHtml = `<code style="color: #38bdf8; font-weight: 600;">${this.escape(r.target_value || r.replacement || "<*>")}</code>`;
      } else {
        const targetVal = r.target_value || r.replacement || "ERROR";
        const sevClass = targetVal.toLowerCase();
        targetHtml = `<span class="badge badge-${sevClass}">${this.escape(targetVal)}</span>`;
      }

      const canManagePreprocess = this.currentUser?.role === "admin" || (typeof this.hasPermission === "function" && this.hasPermission("preprocess:manage"));
      const enabledBadge = canManagePreprocess
        ? (r.enabled
          ? `<span data-config-permission="preprocess:manage" class="badge badge-success" style="cursor: pointer;" onclick="app.togglePreprocessRule('${r.id}', false)" title="点击快速禁用">已启用</span>`
          : `<span data-config-permission="preprocess:manage" class="badge badge-muted" style="cursor: pointer;" onclick="app.togglePreprocessRule('${r.id}', true)" title="点击快速启用">已禁用</span>`)
        : (r.enabled
          ? `<span class="badge badge-success" style="cursor: default;" title="当前用户只读">已启用</span>`
          : `<span class="badge badge-muted" style="cursor: default;" title="当前用户只读">已禁用</span>`);

      const actionsHtml = canManagePreprocess ? `
        <div style="display: flex; gap: 6px;">
          <button class="btn btn-secondary btn-sm" onclick="app.openEditPreprocessRuleModal('${r.id}')">查看 / 编辑</button>
          <button data-config-permission="preprocess:manage" class="btn btn-danger btn-sm" onclick="app.deletePreprocessRule('${r.id}')">删除</button>
        </div>
      ` : `
        <div style="display: flex; gap: 6px;">
          <button class="btn btn-secondary btn-sm" onclick="app.openEditPreprocessRuleModal('${r.id}')">查看详情</button>
        </div>
      `;

      tr.innerHTML = `
        <td><strong>${this.escape(r.name)}</strong></td>
        <td>${typeBadge}</td>
        <td><code style="font-size: 11px; color: #a5b4fc; background: rgba(99, 102, 241, 0.1); padding: 2px 6px; border-radius: 4px;">${this.escape(r.pattern)}</code></td>
        <td>${targetHtml}</td>
        <td><span style="font-family: monospace; font-size: 12px;">${r.priority ?? r.order ?? 10}</span></td>
        <td style="max-width: 260px; font-size: 12px; color: var(--text-muted);">${this.escape(r.description || "-")}</td>
        <td>${enabledBadge}</td>
        <td>${actionsHtml}</td>
      `;
      tbody.appendChild(tr);
    });
  },

  onPreprocessRuleTypeChange() {
    const type = document.getElementById("preprocess-rule-type").value;
    const targetLabel = document.getElementById("label-preprocess-target");
    const targetInput = document.getElementById("preprocess-rule-target");
    const helpText = document.getElementById("preprocess-target-help");

    if (type === "mask") {
      targetLabel.innerText = "目标替换掩码 *";
      targetInput.placeholder = "默认 <*>";
      if (!targetInput.value || targetInput.value === "ERROR" || targetInput.value === "FATAL" || targetInput.value === "WARN") {
        targetInput.value = "<*>";
      }
      helpText.innerHTML = "匹配到的模式部分将被泛化替换为此内容，通常固定为 <code>&lt;*&gt;</code>。";
    } else {
      targetLabel.innerText = "重映射日志级别 *";
      targetInput.placeholder = "如 ERROR, FATAL, WARN, INFO, DEBUG";
      if (!targetInput.value || targetInput.value === "<*>") {
        targetInput.value = "ERROR";
      }
      helpText.innerHTML = "当日志命中此正则表达式时，强制将日志级别提升或重定向为该级别（如 <code>ERROR</code>）。";
    }
  },

  openCreatePreprocessRuleModal() {
    document.getElementById("preprocess-rule-id").value = "";
    document.getElementById("preprocess-rule-name").value = "";
    document.getElementById("preprocess-rule-type").value = "mask";
    document.getElementById("preprocess-rule-priority").value = "10";
    document.getElementById("preprocess-rule-pattern").value = "";
    document.getElementById("preprocess-rule-target").value = "<*>";
    document.getElementById("preprocess-rule-desc").value = "";
    document.getElementById("preprocess-rule-enabled").checked = true;
    this.onPreprocessRuleTypeChange();
    this.openModal("modal-preprocess-rule");
  },

  openEditPreprocessRuleModal(id) {
    const r = this.preprocessRules.find(item => item.id === id);
    if (!r) return;
    document.getElementById("preprocess-rule-id").value = r.id;
    document.getElementById("preprocess-rule-name").value = r.name || "";
    document.getElementById("preprocess-rule-type").value = r.type || "mask";
    document.getElementById("preprocess-rule-priority").value = r.priority ?? r.order ?? 10;
    document.getElementById("preprocess-rule-pattern").value = r.pattern || "";
    document.getElementById("preprocess-rule-target").value = r.target_value || r.replacement || (r.type === "mask" ? "<*>" : "ERROR");
    document.getElementById("preprocess-rule-desc").value = r.description || "";
    document.getElementById("preprocess-rule-enabled").checked = !!r.enabled;
    this.onPreprocessRuleTypeChange();
    this.openModal("modal-preprocess-rule");
  },

  async submitPreprocessRule() {
    const id = document.getElementById("preprocess-rule-id").value.trim();
    const name = document.getElementById("preprocess-rule-name").value.trim();
    const type = document.getElementById("preprocess-rule-type").value;
    const priority = parseInt(document.getElementById("preprocess-rule-priority").value) || 10;
    const pattern = document.getElementById("preprocess-rule-pattern").value.trim();
    const targetValue = document.getElementById("preprocess-rule-target").value.trim();
    const description = document.getElementById("preprocess-rule-desc").value.trim();
    const enabled = document.getElementById("preprocess-rule-enabled").checked;

    if (!name || !pattern || !targetValue) {
      alert("请填写完整的规则名称、正则表达式和目标值！");
      return;
    }

    try {
      const payload = {
        name,
        type,
        priority,
        order: priority,
        pattern,
        target_value: targetValue,
        replacement: targetValue,
        description,
        enabled,
      };

      const url = id ? `/api/preprocess/rules/${id}` : "/api/preprocess/rules";
      const method = id ? "PUT" : "POST";
      const res = await this.api(url, method, payload);
      if (!res.ok) throw new Error(await res.text());

      this.closeModal("modal-preprocess-rule");
      this.loadPreprocessRules();
    } catch (e) {
      alert("保存预处理规则失败: " + e.message);
    }
  },

  async togglePreprocessRule(id, enabled) {
    const r = this.preprocessRules.find(item => item.id === id);
    if (!r) return;
    try {
      const payload = { ...r, enabled };
      const res = await this.api(`/api/preprocess/rules/${id}`, "PUT", payload);
      if (!res.ok) throw new Error(await res.text());
      this.loadPreprocessRules();
    } catch (e) {
      alert("更新规则状态失败: " + e.message);
    }
  },

  async deletePreprocessRule(id) {
    const ok = await this.confirmModal({
      title: "删除预处理规则",
      message: "确定要删除该预处理特征归一化规则吗？",
      description: "⚠️ 说明：删除后将不再对新解析日志和聚类模板生效。",
      type: "warning",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/preprocess/rules/${id}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      this.toastSuccess("预处理规则已成功删除！");
      this.loadPreprocessRules();
    } catch (e) {
      alert("删除规则失败: " + e.message);
    }
  },

  openPreprocessTestModal() {
    document.getElementById("preprocess-test-result-box").style.display = "none";
    if (!document.getElementById("preprocess-test-input").value) {
      this.fillPreprocessTestSample("err");
    }
    this.openModal("modal-preprocess-test");
  },

  fillPreprocessTestSample(type) {
    const input = document.getElementById("preprocess-test-input");
    if (type === "err") {
      input.value = "2026-09-13 14:15:20 [ERR] [client 192.168.1.102:44582] auth token signature invalid (err_code: -1004)";
    } else if (type === "crit") {
      input.value = "2026-09-13 14:18:02 [CRIT] heartbeat lost on cluster node.12 after 30000ms timeout";
    } else if (type === "tenant") {
      input.value = "2026-09-13 14:22:15 [INFO] tenant-882194 executed job flush on cluster-node-1";
    } else if (type === "cluster" || type === "ceph") {
      input.value = "2026-09-13 14:25:01 [WRN] worker-node.4 reported 12 slow requests (> 30.0 sec) during sync";
    }
  },

  async runPreprocessTest() {
    const rawLog = document.getElementById("preprocess-test-input").value.trim();
    if (!rawLog) {
      alert("请输入待试算的原始单行日志！");
      return;
    }

    try {
      const res = await this.api("/api/preprocess/test", "POST", {
        raw_log: rawLog,
        sample_log: rawLog,
        use_persisted: true,
      });
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();

      const resultBox = document.getElementById("preprocess-test-result-box");
      const levelBadge = document.getElementById("preprocess-test-level-badge");
      const cleanedPre = document.getElementById("preprocess-test-cleaned");
      const patternPre = document.getElementById("preprocess-test-pattern");
      const matchedBox = document.getElementById("preprocess-test-matched-box");
      const matchedList = document.getElementById("preprocess-test-matched-list");

      resultBox.style.display = "block";

      const lvl = (data.extracted_level || data.level || "UNKNOWN").toUpperCase();
      const sevClass = lvl.toLowerCase();
      let badgesHtml = `<span class="badge badge-${sevClass}" style="font-size: 12px; padding: 4px 10px;">规范化级别: ${lvl}</span>`;
      if (data.timestamp) {
        badgesHtml += `<span class="badge badge-secondary" style="font-size: 12px; padding: 4px 10px; background: rgba(56, 189, 248, 0.15); color: #38bdf8; border: 1px solid rgba(56, 189, 248, 0.3);">⏱️ 提取时间戳: ${this.escape(data.timestamp)}</span>`;
      }
      levelBadge.innerHTML = badgesHtml;

      cleanedPre.innerText = data.cleaned_log || data.cleaned || "(空)";
      if (patternPre) {
        patternPre.innerText = data.cluster_pattern || data.pattern || data.cleaned_log || data.cleaned || "(空)";
      }

      if (data.matched_rules && data.matched_rules.length > 0) {
        matchedBox.style.display = "block";
        matchedList.innerHTML = data.matched_rules.map(name =>
          `<span class="badge badge-info" style="font-size: 11px;">🎯 ${this.escape(name)}</span>`
        ).join("");
      } else {
        matchedBox.style.display = "none";
        matchedList.innerHTML = "";
      }
    } catch (e) {
      alert("清洗试算失败: " + e.message);
    }
  },

  // ================= 压缩包定制解压脚本管理 =================

  async loadExtractScripts() {
    try {
      const res = await this.api("/api/extract-scripts");
      if (res.ok) {
        this.extractScripts = await res.json();
        this.renderExtractScripts();
      }
    } catch (e) {
      console.error("加载定制解压脚本规则失败:", e);
    }
  },

  renderExtractScripts() {
    const countEl = document.getElementById("subtab-extract-count");
    if (countEl) countEl.innerText = (this.extractScripts || []).length;

    const tbody = document.querySelector("#table-extract-scripts tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    if (!this.extractScripts || this.extractScripts.length === 0) {
      tbody.innerHTML = `<tr><td colspan="9" style="text-align: center; color: var(--text-dim); padding: 20px;">暂无定制解压脚本，点击右上角“添加定制解压脚本”创建</td></tr>`;
      return;
    }

    // 按优先级降序排序展示
    const list = [...this.extractScripts].sort((a, b) => (b.priority || 0) - (a.priority || 0));

    list.forEach(r => {
      const tr = document.createElement("tr");
      const canManageExtract = this.currentUser?.role === "admin" || (typeof this.hasPermission === "function" && this.hasPermission("extract_script:manage"));
      const enabledBadge = canManageExtract
        ? (r.enabled
          ? `<span data-config-permission="extract_script:manage" class="badge badge-success" style="cursor: pointer;" onclick="app.toggleExtractScript('${r.id}', false)" title="点击快速禁用">已启用</span>`
          : `<span data-config-permission="extract_script:manage" class="badge badge-muted" style="cursor: pointer;" onclick="app.toggleExtractScript('${r.id}', true)" title="点击快速启用">已禁用</span>`)
        : (r.enabled
          ? `<span class="badge badge-success" style="cursor: default;" title="当前用户只读">已启用</span>`
          : `<span class="badge badge-muted" style="cursor: default;" title="当前用户只读">已禁用</span>`);

      const scriptTag = r.script_name 
        ? `<code style="color: #38bdf8; font-size: 11px;">${this.escape(r.script_name)}</code>`
        : `<span class="badge badge-info" style="font-size: 11px;">内联脚本</span>`;

      const nestedBadge = r.auto_unpack_nested
        ? `<span class="badge badge-info" style="font-size: 11px;" title="解包后自动递归解压内部释放的子压缩包">递归子包</span>`
        : `<span class="badge badge-muted" style="font-size: 11px;" title="仅解压外层，不对内部嵌套包递归">单层解压</span>`;

      const actionsHtml = canManageExtract ? `
        <div style="display: flex; gap: 6px;">
          <button class="btn btn-secondary btn-sm" onclick="app.openEditExtractScriptModal('${r.id}')">查看 / 编辑</button>
          <button data-config-permission="extract_script:manage" class="btn btn-danger btn-sm" onclick="app.deleteExtractScript('${r.id}')">删除</button>
        </div>
      ` : `
        <div style="display: flex; gap: 6px;">
          <button class="btn btn-secondary btn-sm" onclick="app.openEditExtractScriptModal('${r.id}')">查看脚本</button>
        </div>
      `;

      tr.innerHTML = `
        <td><strong style="color: #f59e0b; font-size: 13px;">${r.priority || 0}</strong></td>
        <td>
          <div style="font-weight: 600; color: var(--text-primary);">${this.escape(r.name)}</div>
          ${r.description ? `<div style="font-size: 11px; color: var(--text-muted); margin-top: 2px;">${this.escape(r.description)}</div>` : ''}
        </td>
        <td><code style="font-size: 11px; color: #a5b4fc; background: rgba(99, 102, 241, 0.1); padding: 2px 6px; border-radius: 4px;">${this.escape(r.archive_pattern)}</code></td>
        <td><span class="badge badge-muted" style="font-size: 11px;">${this.escape(r.interpreter || "/bin/bash")}</span></td>
        <td>${scriptTag}</td>
        <td>${nestedBadge}</td>
        <td><span style="font-size: 12px; color: var(--text-dim);">${r.timeout_seconds || 600}s</span></td>
        <td>${enabledBadge}</td>
        <td>${actionsHtml}</td>
      `;
      tbody.appendChild(tr);
    });
  },

  openCreateExtractScriptModal() {
    document.getElementById("extract-script-id").value = "";
    document.getElementById("extract-script-name").value = "";
    document.getElementById("extract-script-pattern").value = "(?i).*\\.tar\\.zst$";
    document.getElementById("extract-script-priority").value = "10";
    document.getElementById("extract-script-interpreter").value = "/bin/bash";
    document.getElementById("extract-script-content").value = `#!/bin/bash\nARCHIVE=$1\nOUT_DIR=$2\n\n# 检查解压工具\nif ! command -v zstd &>/dev/null; then\n  echo "zstd 未安装，请在节点安装 zstd 软件包" >&2\n  exit 1\nfi\n\n# 解压到指定目录\ntar --zstd -xf "$ARCHIVE" -C "$OUT_DIR"\n`;
    document.getElementById("extract-script-desc").value = "";
    document.getElementById("extract-script-timeout").value = "600";
    document.getElementById("extract-script-nested").checked = true;
    document.getElementById("extract-script-merge-prefixes").checked = true;
    document.getElementById("extract-script-enabled").checked = true;

    const fileInput = document.getElementById("extract-script-file-input");
    if (fileInput) fileInput.value = "";
    const fileNameDiv = document.getElementById("extract-script-file-name");
    if (fileNameDiv) { fileNameDiv.style.display = "none"; fileNameDiv.innerText = ""; }

    this.openModal("modal-extract-script");
  },

  openEditExtractScriptModal(id) {
    const r = (this.extractScripts || []).find(x => x.id === id);
    if (!r) return;

    document.getElementById("extract-script-id").value = r.id;
    document.getElementById("extract-script-name").value = r.name || "";
    document.getElementById("extract-script-pattern").value = r.archive_pattern || "";
    document.getElementById("extract-script-priority").value = r.priority ?? 10;
    document.getElementById("extract-script-interpreter").value = r.interpreter || "/bin/bash";
    document.getElementById("extract-script-content").value = r.script_content || "";
    document.getElementById("extract-script-desc").value = r.description || "";
    document.getElementById("extract-script-timeout").value = r.timeout_seconds || 600;
    document.getElementById("extract-script-nested").checked = r.auto_unpack_nested !== false;
    document.getElementById("extract-script-merge-prefixes").checked = r.auto_merge_prefixes !== false;
    document.getElementById("extract-script-enabled").checked = r.enabled !== false;

    const fileNameDiv = document.getElementById("extract-script-file-name");
    if (fileNameDiv) {
      if (r.script_name) {
        fileNameDiv.innerText = `当前已挂载脚本: ${r.script_name}`;
        fileNameDiv.style.display = "block";
      } else {
        fileNameDiv.style.display = "none";
        fileNameDiv.innerText = "";
      }
    }

    this.openModal("modal-extract-script");
  },

  onExtractScriptFileSelected(e) {
    const file = e.target.files && e.target.files[0];
    if (!file) return;

    const reader = new FileReader();
    reader.onload = (evt) => {
      document.getElementById("extract-script-content").value = evt.target.result;
      const fileNameDiv = document.getElementById("extract-script-file-name");
      if (fileNameDiv) {
        fileNameDiv.innerText = `已导入本地文件: ${file.name} (${(file.size / 1024).toFixed(1)} KB)`;
        fileNameDiv.style.display = "block";
      }
      if (!document.getElementById("extract-script-name").value) {
        document.getElementById("extract-script-name").value = file.name.replace(/\.[^/.]+$/, "");
      }
      this.toast(`成功导入脚本文件: ${file.name}`, "success");
    };
    reader.onerror = () => {
      this.toast("读取脚本文件失败", "error");
    };
    reader.readAsText(file);
  },

  insertExtractScriptSample(type) {
    const area = document.getElementById("extract-script-content");
    if (type === 'zst') {
      area.value = `#!/bin/bash\nARCHIVE=$1\nOUT_DIR=$2\n\nif ! command -v zstd &>/dev/null; then\n  echo "zstd 未安装，请在节点安装 zstd 软件包" >&2\n  exit 1\nfi\n\ntar --zstd -xf "$ARCHIVE" -C "$OUT_DIR"\n`;
      document.getElementById("extract-script-pattern").value = "(?i).*\\.tar\\.zst$";
    } else if (type === 'xz') {
      area.value = `#!/bin/bash\nARCHIVE=$1\nOUT_DIR=$2\n\ntar -xJf "$ARCHIVE" -C "$OUT_DIR"\n`;
      document.getElementById("extract-script-pattern").value = "(?i).*\\.tar\\.xz$";
    }
    this.toast("已填入标准模板", "info");
  },

  async submitExtractScript() {
    const id = document.getElementById("extract-script-id").value;
    const name = document.getElementById("extract-script-name").value.trim();
    const pattern = document.getElementById("extract-script-pattern").value.trim();
    const priority = parseInt(document.getElementById("extract-script-priority").value, 10) || 0;
    const interpreter = document.getElementById("extract-script-interpreter").value;
    const content = document.getElementById("extract-script-content").value;
    const desc = document.getElementById("extract-script-desc").value.trim();
    const timeout = parseInt(document.getElementById("extract-script-timeout").value, 10) || 600;
    const nested = document.getElementById("extract-script-nested").checked;
    const merge = document.getElementById("extract-script-merge-prefixes").checked;
    const enabled = document.getElementById("extract-script-enabled").checked;

    if (!name || !pattern || !content) {
      this.toast("规则名称、匹配正则表达式与脚本代码不能为空", "warning");
      return;
    }

    const payload = {
      name,
      archive_pattern: pattern,
      priority,
      interpreter,
      script_content: content,
      description: desc,
      timeout_seconds: timeout,
      auto_unpack_nested: nested,
      auto_merge_prefixes: merge,
      enabled,
    };

    try {
      const url = id ? `/api/extract-scripts/${id}` : "/api/extract-scripts";
      const method = id ? "PUT" : "POST";
      const res = await this.api(url, method, payload);
      if (res.ok) {
        this.toast(id ? "定制解压脚本规则已更新" : "定制解压脚本规则已添加", "success");
        this.closeModal("modal-extract-script");
        this.loadExtractScripts();
      } else {
        const err = await res.json().catch(() => ({}));
        this.toast(err.error || "保存失败", "error");
      }
    } catch (e) {
      this.toast("保存定制解压脚本发生网络错误: " + e.message, "error");
    }
  },

  async toggleExtractScript(id, state) {
    try {
      const res = await this.api(`/api/extract-scripts/${id}`, "PUT", { enabled: state });
      if (res.ok) {
        this.toast(`解压规则已${state ? '启用' : '禁用'}`, "success");
        this.loadExtractScripts();
      } else {
        const err = await res.json().catch(() => ({}));
        this.toast(err.error || "状态切换失败", "error");
      }
    } catch (e) {
      this.toast("切换状态异常: " + e.message, "error");
    }
  },

  async deleteExtractScript(id) {
    const ok = await this.confirmModal({
      title: "删除定制解压脚本规则",
      message: "确定要删除该定制解压脚本规则吗？",
      description: "⚠️ 删除后匹配该规则的压缩包将无法继续使用此自定义脚本解压，系统将回退使用默认内置引擎解压。",
      type: "danger",
      confirmText: "删除规则",
      cancelText: "取消"
    });
    if (!ok) return;
    try {
      const res = await this.api(`/api/extract-scripts/${id}`, "DELETE");
      if (res.ok) {
        this.toast("定制解压脚本规则已删除", "success");
        this.loadExtractScripts();
      } else {
        const err = await res.json().catch(() => ({}));
        this.toast(err.error || "删除失败", "error");
      }
    } catch (e) {
      this.toast("删除失败: " + e.message, "error");
    }
  },

  openTestExtractScriptModal() {
    document.getElementById("test-extract-filename").value = "storage_cluster_dump.tar.zst";
    const resultBox = document.getElementById("test-extract-result");
    if (resultBox) {
      resultBox.style.display = "none";
      resultBox.innerHTML = "";
    }
    this.openModal("modal-extract-script-test");
  },

  async runExtractScriptTest() {
    const filename = document.getElementById("test-extract-filename").value.trim();
    if (!filename) {
      this.toast("请输入待测试压缩包文件名", "warning");
      return;
    }

    const resultBox = document.getElementById("test-extract-result");
    resultBox.style.display = "block";
    resultBox.innerHTML = `<div style="text-align: center; color: var(--text-muted); padding: 12px;">⏳ 正在匹配系统已生效解压规则库...</div>`;

    try {
      const res = await this.api("/api/extract-scripts/test", "POST", { filename });
      if (res.ok) {
        const data = await res.json();
        if (data.matched && data.rule) {
          const r = data.rule;
          resultBox.innerHTML = `
            <div style="background: rgba(16, 185, 129, 0.1); border: 1px solid rgba(16, 185, 129, 0.3); border-radius: 6px; padding: 14px;">
              <div style="display: flex; align-items: center; justify-content: space-between; margin-bottom: 8px;">
                <span style="font-weight: 600; color: #10b981; font-size: 14px;">🎯 匹配成功！命中规则</span>
                <span class="badge badge-success">优先级: ${r.priority}</span>
              </div>
              <div style="font-size: 13px; margin-bottom: 6px;"><strong>规则名称:</strong> ${this.escape(r.name)}</div>
              <div style="font-size: 12px; margin-bottom: 4px;"><strong>匹配正则:</strong> <code style="color: #a5b4fc;">${this.escape(r.archive_pattern)}</code></div>
              <div style="font-size: 12px; margin-bottom: 4px;"><strong>执行解释器:</strong> ${this.escape(r.interpreter)}</div>
              <div style="font-size: 12px; margin-bottom: 4px;"><strong>超时限制:</strong> ${r.timeout_seconds} 秒</div>
              <div style="font-size: 12px; margin-bottom: 4px;"><strong>嵌套子包递归:</strong> ${r.auto_unpack_nested ? '✅ 是' : '❌ 否'}</div>
              <div style="font-size: 12px;"><strong>状态:</strong> ${r.enabled ? '🟢 已启用' : '🔴 已禁用'}</div>
            </div>
          `;
        } else {
          resultBox.innerHTML = `
            <div style="background: rgba(148, 163, 184, 0.1); border: 1px solid rgba(148, 163, 184, 0.2); border-radius: 6px; padding: 14px;">
              <div style="color: var(--text-muted); font-size: 13px; margin-bottom: 6px;">⚪ 未命中任何定制解压脚本规则</div>
              <div style="font-size: 12px; color: var(--text-dim);">该包名将走系统默认内置解压流程（支持 .zip, .tar, .tar.gz, .tgz, .tar.bz2 等基础格式）。</div>
            </div>
          `;
        }
      } else {
        const err = await res.json().catch(() => ({}));
        resultBox.innerHTML = `<div style="color: #ef4444; font-size: 12px;">测试失败: ${this.escape(err.error || "未知错误")}</div>`;
      }
    } catch (e) {
      resultBox.innerHTML = `<div style="color: #ef4444; font-size: 12px;">网络错误: ${this.escape(e.message)}</div>`;
    }
  },

  // ================= 自定义工具程序库与节点分发管理 =================

  async loadTools() {
    try {
      const res = await this.api("/api/tools");
      if (res.ok) {
        this.tools = await res.json();
        this.renderTools();
      }
    } catch (e) {
      console.error("加载自定义工具列表失败:", e);
    }
  },

  renderTools() {
    const countEl = document.getElementById("subtab-tools-count");
    if (countEl) countEl.innerText = (this.tools || []).length;

    const totalEl = document.getElementById("stat-tool-total");
    if (totalEl) totalEl.innerText = (this.tools || []).length;

    // 统计同步正常与全节点覆盖
    let syncedCount = 0;
    let allScopeCount = 0;
    (this.tools || []).forEach(t => {
      if (t.target_scope === "all" || !t.target_scope) allScopeCount++;
      const statuses = Object.values(t.sync_status || {});
      if (statuses.length > 0 && statuses.every(s => s.status === "synced")) {
        syncedCount++;
      }
    });

    const statSyncedEl = document.getElementById("stat-tool-synced");
    if (statSyncedEl) statSyncedEl.innerText = syncedCount;

    const statAllScopeEl = document.getElementById("stat-tool-all-scope");
    if (statAllScopeEl) statAllScopeEl.innerText = allScopeCount;

    const tbody = document.querySelector("#table-tools tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    if (!this.tools || this.tools.length === 0) {
      tbody.innerHTML = `<tr><td colspan="8" style="text-align: center; color: var(--text-dim); padding: 20px;">暂无工具程序，点击右上角“上传工具程序”进行添加与集群分发</td></tr>`;
      return;
    }

    const formatBytes = (bytes) => {
      if (!bytes || bytes === 0) return "0 B";
      const k = 1024;
      const sizes = ["B", "KB", "MB", "GB"];
      const i = Math.floor(Math.log(bytes) / Math.log(k));
      return (bytes / Math.pow(k, i)).toFixed(1) + " " + sizes[i];
    };

    const scopeLabels = {
      all: '<span class="badge badge-info" style="font-size: 11px;">全部节点 (默认)</span>',
      manager: '<span class="badge badge-purple" style="font-size: 11px;">仅 Manager</span>',
      workers: '<span class="badge badge-warning" style="font-size: 11px;">全部 Worker</span>',
      custom: '<span class="badge badge-muted" style="font-size: 11px;">指定 Worker</span>',
    };

    this.tools.forEach(t => {
      const tr = document.createElement("tr");

      const canManageTool = this.currentUser?.role === "admin" || (typeof this.hasPermission === "function" && this.hasPermission("tool:manage"));
      const enabledBadge = canManageTool
        ? (t.enabled
          ? `<span data-config-permission="tool:manage" class="badge badge-success" style="cursor: pointer;" onclick="app.toggleTool('${t.id}', false)" title="点击快速禁用">已启用</span>`
          : `<span data-config-permission="tool:manage" class="badge badge-muted" style="cursor: pointer;" onclick="app.toggleTool('${t.id}', true)" title="点击快速启用">已禁用</span>`)
        : (t.enabled
          ? `<span class="badge badge-success" style="cursor: default;" title="当前用户只读">已启用</span>`
          : `<span class="badge badge-muted" style="cursor: default;" title="当前用户只读">已禁用</span>`);

      // 计算节点同步状态概览
      const syncStatuses = Object.values(t.sync_status || {});
      const totalNodes = syncStatuses.length;
      const successNodes = syncStatuses.filter(s => s.status === "synced").length;
      const failedNodes = syncStatuses.filter(s => s.status === "failed").length;

      let syncBadge = "";
      if (totalNodes === 0) {
        syncBadge = `<span class="badge badge-muted" style="font-size: 11px; cursor: pointer;" onclick="app.showToolSyncDetails('${t.id}')">未分发</span>`;
      } else if (failedNodes > 0) {
        syncBadge = `<span class="badge badge-danger" style="font-size: 11px; cursor: pointer;" onclick="app.showToolSyncDetails('${t.id}')" title="${failedNodes} 个节点分发失败">${successNodes}/${totalNodes} 异常</span>`;
      } else if (successNodes === totalNodes) {
        syncBadge = `<span class="badge badge-success" style="font-size: 11px; cursor: pointer;" onclick="app.showToolSyncDetails('${t.id}')" title="全部节点分发正常">${successNodes}/${totalNodes} 已就绪</span>`;
      } else {
        syncBadge = `<span class="badge badge-warning" style="font-size: 11px; cursor: pointer;" onclick="app.showToolSyncDetails('${t.id}')">${successNodes}/${totalNodes} 同步中</span>`;
      }

      const updatedStr = t.updated_at ? new Date(t.updated_at).toLocaleString() : "-";

      const actionsHtml = canManageTool ? `
        <div style="display: flex; gap: 4px; flex-wrap: wrap;">
          <button data-config-permission="tool:manage" class="btn btn-secondary btn-xs" onclick="app.syncTool('${t.id}')" title="立即重新向目标节点分发">分发</button>
          <button class="btn btn-secondary btn-xs" onclick="app.openEditToolModal('${t.id}')">查看 / 编辑</button>
          <button data-config-permission="tool:manage" class="btn btn-danger btn-xs" onclick="app.deleteTool('${t.id}')">删除</button>
        </div>
      ` : `
        <div style="display: flex; gap: 4px; flex-wrap: wrap;">
          <button class="btn btn-secondary btn-xs" onclick="app.openEditToolModal('${t.id}')">查看详情</button>
        </div>
      `;

      tr.innerHTML = `
        <td>
          <div style="font-weight: 600; color: var(--text-primary);">${this.escape(t.name)}</div>
          ${t.description ? `<div style="font-size: 11px; color: var(--text-muted); margin-top: 2px;">${this.escape(t.description)}</div>` : ''}
          ${t.version ? `<div style="font-size: 10px; color: #a5b4fc; margin-top: 1px;">版本: ${this.escape(t.version)}</div>` : ''}
        </td>
        <td><code style="font-size: 12px; color: #38bdf8; background: rgba(56, 189, 248, 0.1); padding: 2px 6px; border-radius: 4px;">${this.escape(t.filename)}</code></td>
        <td><span style="font-size: 12px; color: var(--text-dim);">${formatBytes(t.file_size)}</span></td>
        <td>${scopeLabels[t.target_scope] || scopeLabels.all}</td>
        <td>
          <div style="display: flex; align-items: center; gap: 6px;">
            ${syncBadge}
            <a href="javascript:void(0)" onclick="app.showToolSyncDetails('${t.id}')" style="font-size: 11px; color: #38bdf8; text-decoration: underline;">详情</a>
          </div>
        </td>
        <td>${enabledBadge}</td>
        <td><span style="font-size: 11px; color: var(--text-dim);">${updatedStr}</span></td>
        <td>${actionsHtml}</td>
      `;
      tbody.appendChild(tr);
    });
  },

  openUploadToolModal() {
    document.getElementById("modal-tool-title").innerText = "📤 上传自定义工具程序";
    document.getElementById("tool-id").value = "";
    document.getElementById("tool-name").value = "";
    document.getElementById("tool-filename").value = "";
    document.getElementById("tool-filename").removeAttribute("readonly");
    document.getElementById("tool-desc").value = "";
    document.getElementById("tool-version").value = "";
    document.getElementById("tool-target-scope").value = "all";
    document.getElementById("tool-custom-nodes").value = "";
    document.getElementById("tool-custom-nodes-group").style.display = "none";
    document.getElementById("tool-enabled").checked = true;

    const fileInput = document.getElementById("tool-file-input");
    if (fileInput) fileInput.value = "";
    const fileNameSpan = document.getElementById("tool-file-selected-name");
    if (fileNameSpan) fileNameSpan.innerText = "未选择文件";
    const reqMark = document.getElementById("tool-file-required-mark");
    if (reqMark) reqMark.style.display = "inline";

    const errBanner = document.getElementById("tool-upload-error-banner");
    if (errBanner) errBanner.style.display = "none";

    this.openModal("modal-tool-upload");
  },

  openEditToolModal(id) {
    const t = (this.tools || []).find(x => x.id === id);
    if (!t) return;

    document.getElementById("modal-tool-title").innerText = "✏️ 编辑工具程序配置";
    document.getElementById("tool-id").value = t.id;
    document.getElementById("tool-name").value = t.name || "";
    document.getElementById("tool-filename").value = t.filename || "";
    document.getElementById("tool-filename").setAttribute("readonly", "readonly");
    document.getElementById("tool-desc").value = t.description || "";
    document.getElementById("tool-version").value = t.version || "";
    document.getElementById("tool-target-scope").value = t.target_scope || "all";
    document.getElementById("tool-custom-nodes").value = (t.target_nodes || []).join(", ");
    document.getElementById("tool-custom-nodes-group").style.display = t.target_scope === "custom" ? "block" : "none";
    document.getElementById("tool-enabled").checked = !!t.enabled;

    const fileInput = document.getElementById("tool-file-input");
    if (fileInput) fileInput.value = "";
    const fileNameSpan = document.getElementById("tool-file-selected-name");
    if (fileNameSpan) fileNameSpan.innerText = "已保留原文件 (重新上传将覆盖)";
    const reqMark = document.getElementById("tool-file-required-mark");
    if (reqMark) reqMark.style.display = "none";

    const errBanner = document.getElementById("tool-upload-error-banner");
    if (errBanner) errBanner.style.display = "none";

    this.openModal("modal-tool-upload");
  },

  showToolUploadError(title, detail, solution) {
    const banner = document.getElementById("tool-upload-error-banner");
    if (!banner) return;
    const titleEl = document.getElementById("tool-error-title");
    const detailEl = document.getElementById("tool-error-detail");
    const solutionEl = document.getElementById("tool-error-solution");
    if (titleEl) titleEl.innerText = title || "操作失败";
    if (detailEl) {
      detailEl.innerText = detail || "";
      detailEl.style.display = detail ? "block" : "none";
    }
    if (solutionEl) {
      solutionEl.innerHTML = solution ? `💡 <strong>排障建议：</strong>${this.escape(solution)}` : "";
      solutionEl.style.display = solution ? "block" : "none";
    }
    banner.style.display = "block";
  },

  onToolScopeChange(val) {
    const group = document.getElementById("tool-custom-nodes-group");
    if (group) {
      group.style.display = val === "custom" ? "block" : "none";
    }
  },

  onToolFileSelected(e) {
    const file = e.target.files && e.target.files[0];
    const nameSpan = document.getElementById("tool-file-selected-name");
    if (!file) {
      if (nameSpan) nameSpan.innerText = "未选择文件";
      return;
    }
    if (nameSpan) {
      nameSpan.innerText = `${file.name} (${(file.size / 1024).toFixed(1)} KB)`;
    }

    // 若名称或目标文件名为空，自动以文件名预填充
    const toolNameInput = document.getElementById("tool-name");
    const filenameInput = document.getElementById("tool-filename");
    if (toolNameInput && !toolNameInput.value.trim()) {
      toolNameInput.value = file.name;
    }
    if (filenameInput && !filenameInput.value.trim() && !filenameInput.hasAttribute("readonly")) {
      filenameInput.value = file.name;
    }
  },

  async submitTool() {
    const id = document.getElementById("tool-id").value;
    const name = document.getElementById("tool-name").value.trim();
    const filename = document.getElementById("tool-filename").value.trim();
    const desc = document.getElementById("tool-desc").value.trim();
    const version = document.getElementById("tool-version").value.trim();
    const targetScope = document.getElementById("tool-target-scope").value;
    const customNodesStr = document.getElementById("tool-custom-nodes").value.trim();
    const enabled = document.getElementById("tool-enabled").checked;
    const fileInput = document.getElementById("tool-file-input");
    const file = fileInput && fileInput.files && fileInput.files[0];

    // 清空先前的错误诊断面板
    const errBanner = document.getElementById("tool-upload-error-banner");
    if (errBanner) errBanner.style.display = "none";

    if (!name) {
      this.showToolUploadError("❌ 请输入工具名称", "工具名称为必填项", "例如：Zstandard 解压工具 (zstd)");
      this.toastWarning("请输入工具名称");
      return;
    }
    if (!filename) {
      this.showToolUploadError("❌ 请输入目标文件名", "目标可执行文件名/命令名为必填项", "例如：zstd 或 7zz");
      this.toastWarning("请输入目标文件名");
      return;
    }

    const customNodes = customNodesStr
      ? customNodesStr.split(",").map(s => s.trim()).filter(Boolean)
      : [];

    const submitBtn = document.getElementById("btn-submit-tool");
    if (submitBtn) {
      submitBtn.disabled = true;
      submitBtn.innerText = "正在保存并分发...";
    }

    try {
      let res = null;
      if (!id) {
        // 新增上传：必须有文件
        if (!file) {
          this.showToolUploadError("❌ 请选择要上传的程序文件", "新增工具程序必须提供可执行文件或脚本", "点击“选择文件...”按钮上传 Linux ELF 二进制或 Shell/Python 脚本");
          this.toastWarning("请选择要上传的工具程序文件");
          if (submitBtn) { submitBtn.disabled = false; submitBtn.innerText = "💾 保存并分发"; }
          return;
        }

        const formData = new FormData();
        formData.append("file", file);
        formData.append("name", name);
        formData.append("filename", filename);
        formData.append("description", desc);
        formData.append("version", version);
        formData.append("target_scope", targetScope);
        formData.append("target_nodes", JSON.stringify(customNodes));
        formData.append("enabled", String(enabled));

        res = await this.api("/api/tools", {
          method: "POST",
          body: formData,
        });
      } else {
        // 编辑：若重新选择了新文件，使用 multipart/form-data 重新上传；否则使用 JSON 更新元数据
        if (file) {
          const formData = new FormData();
          formData.append("file", file);
          formData.append("name", name);
          formData.append("filename", filename);
          formData.append("description", desc);
          formData.append("version", version);
          formData.append("target_scope", targetScope);
          formData.append("target_nodes", JSON.stringify(customNodes));
          formData.append("enabled", String(enabled));

          res = await this.api(`/api/tools/${encodeURIComponent(id)}`, {
            method: "PUT",
            body: formData,
          });
        } else {
          const payload = {
            name: name,
            description: desc,
            version: version,
            target_scope: targetScope,
            target_nodes: customNodes,
            enabled: enabled,
          };

          res = await this.api(`/api/tools/${encodeURIComponent(id)}`, {
            method: "PUT",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(payload),
          });
        }
      }

      if (!res.ok) {
        let errData = null;
        try {
          errData = await res.json();
        } catch (_) {
          const text = await res.text().catch(() => "");
          errData = { error: text || "保存失败" };
        }
        const errMsg = (errData && errData.error) || "保存失败";
        const errDetail = (errData && errData.details) || "";
        const errSolution = (errData && errData.solution) || "请检查配置或输入内容后重试";

        this.showToolUploadError(`❌ ${errMsg}`, errDetail, errSolution);
        this.toastError(`❌ ${errMsg}${errDetail ? ": " + errDetail : ""}`, 6000);
        return;
      }

      const savedTool = await res.json().catch(() => null);
      this.closeModal("modal-tool-upload");
      await this.loadTools();

      const toolTitle = (savedTool && savedTool.name) || name;
      const toolId = (savedTool && savedTool.id) || id;
      // 启动 SRE 集群节点异步分发跟踪器
      this.trackToolDistribution(toolId, toolTitle);
    } catch (e) {
      this.showToolUploadError("❌ 网络或系统异常", e.message, "请检查网络连接或确认管理节点后台运行正常");
      this.toastError("操作失败: " + e.message);
    } finally {
      if (submitBtn) {
        submitBtn.disabled = false;
        submitBtn.innerText = "💾 保存并分发";
      }
    }
  },

  trackToolDistribution(toolId, toolTitle) {
    if (!toolId) return;
    this.toastInfo(`🚀 已保存工具「${toolTitle}」，正在追踪集群各节点同步状态...`, 3000);
    let pollCount = 0;
    const maxPolls = 10;
    const intervalMs = 1200;

    const poll = async () => {
      pollCount++;
      try {
        const res = await this.api(`/api/tools/${encodeURIComponent(toolId)}`);
        if (!res.ok) return;
        const tool = await res.json();
        const syncMap = tool.sync_status || {};
        const statuses = Object.values(syncMap);
        const total = statuses.length;
        if (total === 0) {
          if (pollCount < maxPolls) setTimeout(poll, intervalMs);
          return;
        }

        const failedNodes = statuses.filter(s => s.status === "failed");
        const syncedNodes = statuses.filter(s => s.status === "synced");

        if (failedNodes.length > 0) {
          const failedNames = failedNodes.map(f => f.node_name || f.node_id).join(", ");
          this.toastError(`⚠️ 工具「${toolTitle}」节点分发异常！${failedNodes.length}/${total} 节点同步失败 (${failedNames})。点击“详情”可查看具体报错并重试`, 8000);
          this.loadTools();
          return;
        }

        if (syncedNodes.length === total) {
          this.toastSuccess(`✔ 工具「${toolTitle}」全集群节点已同步就绪 (${total}/${total})！`);
          this.loadTools();
          return;
        }

        if (pollCount < maxPolls) {
          setTimeout(poll, intervalMs);
        } else {
          this.loadTools();
        }
      } catch (e) {
        console.warn("工具分发状态追踪异常:", e);
      }
    };

    setTimeout(poll, intervalMs);
  },

  async toggleTool(id, state) {
    try {
      const res = await this.api(`/api/tools/${encodeURIComponent(id)}`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ enabled: state }),
      });
      if (res.ok) {
        await this.loadTools();
      } else {
        const err = await res.text();
        alert("操作失败: " + err);
      }
    } catch (e) {
      alert("网络错误: " + e.message);
    }
  },

  async deleteTool(id) {
    const t = (this.tools || []).find(x => x.id === id);
    const toolDesc = t ? `【<strong style="color: #f87171;">${this.escape(t.name)} (${this.escape(t.filename)})</strong>】` : "该工具程序";
    const ok = await this.confirmModal({
      title: "删除自定义工具程序",
      message: `确定要彻底删除工具程序 ${toolDesc} 吗？`,
      description: "⚠️ 删除后将同时从管理节点以及所有业务 Worker 节点物理移除该工具可执行文件！",
      type: "danger",
      confirmText: "彻底删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/tools/${encodeURIComponent(id)}`, {
        method: "DELETE",
      });
      if (res.ok) {
        await this.loadTools();
      } else {
        const err = await res.text();
        alert("删除失败: " + err);
      }
    } catch (e) {
      alert("网络错误: " + e.message);
    }
  },

  async syncTool(id) {
    const t = (this.tools || []).find(x => x.id === id);
    if (!t) return;
    try {
      const res = await this.api(`/api/tools/${encodeURIComponent(id)}/sync`, {
        method: "POST",
      });
      if (res.ok) {
        this.toast(`已触发「${t.name}」向所有目标节点的重新分发同步！`, "success");
        await this.loadTools();
      } else {
        const err = await res.text();
        this.toast("分发失败: " + err, "error");
      }
    } catch (e) {
      this.toast("网络错误: " + e.message, "error");
    }
  },

  async syncAllTools() {
    const ok = await this.confirmModal({
      title: "全量重新分发工具程序",
      message: "确定要向所有目标节点触发重新同步所有已启用的工具程序吗？",
      description: "系统将向集群内所有在线 Worker 节点并发推送最新版本的自定义工具文件并验证 SHA256 哈希完整性。",
      type: "info",
      confirmText: "开始全量分发",
      cancelText: "取消"
    });
    if (!ok) return;
    try {
      const res = await this.api("/api/tools/sync-all", {
        method: "POST",
      });
      if (res.ok) {
        const data = await res.json();
        this.toast(data.message || "全量重新分发任务已触发！", "success");
        await this.loadTools();
      } else {
        const err = await res.text();
        this.toast("触发全量同步失败: " + err, "error");
      }
    } catch (e) {
      alert("网络错误: " + e.message);
    }
  },

  showToolSyncDetails(id) {
    const t = (this.tools || []).find(x => x.id === id);
    if (!t) return;

    document.getElementById("sync-detail-tool-name").innerText = t.name || "-";
    document.getElementById("sync-detail-tool-filename").innerText = t.filename || "-";

    const scopeLabels = {
      all: "全部节点",
      manager: "仅 Manager",
      workers: "全部 Worker",
      custom: "指定 Worker",
    };
    const scopeEl = document.getElementById("sync-detail-tool-scope");
    if (scopeEl) scopeEl.innerText = scopeLabels[t.target_scope] || t.target_scope || "全部节点";

    const btnResync = document.getElementById("btn-resync-single-tool");
    if (btnResync) {
      btnResync.onclick = async () => {
        await app.syncTool(t.id);
        app.showToolSyncDetails(t.id);
      };
    }

    const tbody = document.querySelector("#table-tool-sync-detail tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    const syncMap = t.sync_status || {};
    const keys = Object.keys(syncMap);

    if (keys.length === 0) {
      tbody.innerHTML = `<tr><td colspan="6" style="text-align: center; color: var(--text-dim); padding: 14px;">暂无节点同步记录，可点击上方“立即重新分发”触发同步</td></tr>`;
    } else {
      keys.forEach(k => {
        const s = syncMap[k];
        const tr = document.createElement("tr");

        let statusBadge = "";
        if (s.status === "synced") {
          statusBadge = '<span class="badge badge-success">已同步</span>';
        } else if (s.status === "failed") {
          statusBadge = '<span class="badge badge-danger">失败</span>';
        } else {
          statusBadge = '<span class="badge badge-warning">同步中</span>';
        }

        const syncedAtStr = s.synced_at ? new Date(s.synced_at).toLocaleString() : "-";

        tr.innerHTML = `
          <td><strong>${this.escape(s.node_id || k)}</strong></td>
          <td><span class="badge badge-muted">${this.escape(s.node_role || "-")}</span></td>
          <td><span style="font-family: monospace; font-size: 11px;">${this.escape(s.node_addr || "-")}</span></td>
          <td>${statusBadge}</td>
          <td><span style="font-size: 12px; color: ${s.status === 'failed' ? '#ef4444' : 'var(--text-muted)'};">${this.escape(s.message || "-")}</span></td>
          <td><span style="font-size: 11px; color: var(--text-dim);">${syncedAtStr}</span></td>
        `;
        tbody.appendChild(tr);
      });
    }

    this.openModal("modal-tool-sync-detail");
  },

  // ================= 软件版本识别规则管理 =================

  async loadVersionRules() {
    try {
      const res = await this.api("/api/version-rules");
      if (res.ok) {
        this.versionRules = await res.json() || [];
        const badge = document.getElementById("subtab-version-rules-count");
        if (badge) badge.innerText = this.versionRules.length;
        this.renderVersionRules();
      }
    } catch (e) {
      console.error("加载软件版本识别规则失败:", e);
    }
  },

  renderVersionRules() {
    const tbody = document.querySelector("#table-version-rules tbody");
    if (!tbody) return;
    const list = Array.isArray(this.versionRules) ? this.versionRules : [];
    tbody.innerHTML = "";
    if (list.length === 0) {
      tbody.innerHTML = `<tr><td colspan="8" style="text-align: center; color: var(--text-muted); padding: 24px;">暂无软件版本识别规则，请点击右上角「➕ 添加版本识别规则」</td></tr>`;
      return;
    }

    const canManage = this.hasPermission && (this.hasPermission("extract_script:manage") || this.hasPermission("rule:edit"));
    list.forEach(rule => {
      const tr = document.createElement("tr");
      const modeBadge = rule.parser_mode === "script"
        ? `<span class="badge badge-info">📜 脚本 (${this.escape(rule.interpreter || "/bin/bash")})</span>`
        : `<span class="badge badge-primary">🔎 正则</span>`;
      const summaryText = rule.parser_mode === "script"
        ? (rule.script_content || "").split("\n")[0]
        : (rule.regex_pattern || "");
      const statusBadge = rule.enabled
        ? `<span class="badge badge-success" style="${canManage ? 'cursor:pointer;' : ''}" onclick="${canManage ? `app.toggleVersionRule('${rule.id}', false)` : ''}">已启用</span>`
        : `<span class="badge badge-muted" style="${canManage ? 'cursor:pointer;' : ''}" onclick="${canManage ? `app.toggleVersionRule('${rule.id}', true)` : ''}">已禁用</span>`;

      tr.innerHTML = `
        <td><span class="badge badge-muted">${rule.priority || 100}</span></td>
        <td><strong>${this.escape(rule.name)}</strong>${rule.description ? `<div style="font-size:11px;color:var(--text-muted);">${this.escape(rule.description)}</div>` : ""}</td>
        <td>${rule.software ? `<span class="badge badge-info">${this.escape(rule.software)}</span>` : `<span style="color:var(--text-muted);">-</span>`}</td>
        <td><code style="font-size:11px;">${this.escape(rule.file_pattern)}</code></td>
        <td>${modeBadge}</td>
        <td><code style="font-size:11px; max-width: 240px; display: inline-block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;" title="${this.escape(summaryText)}">${this.escape(summaryText)}</code></td>
        <td>${statusBadge}</td>
        <td>
          ${canManage ? `
            <button class="btn btn-secondary btn-xs" onclick="app.openEditVersionRuleModal('${rule.id}')">✏️ 编辑</button>
            <button class="btn btn-danger btn-xs" onclick="app.deleteVersionRule('${rule.id}')">🗑️ 删除</button>
          ` : `<span style="color:var(--text-muted); font-size:12px;">只读</span>`}
        </td>
      `;
      tbody.appendChild(tr);
    });
  },

  onVersionRuleModeChange() {
    const mode = document.getElementById("version-rule-mode")?.value || "regex";
    const regexGroup = document.getElementById("version-rule-regex-group");
    const scriptGroup = document.getElementById("version-rule-script-group");
    if (regexGroup) regexGroup.style.display = mode === "script" ? "none" : "block";
    if (scriptGroup) scriptGroup.style.display = mode === "script" ? "block" : "none";
  },

  fillVersionScriptTemplate() {
    const interp = document.getElementById("version-rule-interpreter")?.value || "/bin/bash";
    const area = document.getElementById("version-rule-script");
    if (!area) return;
    if (interp === "python3") {
      area.value = `import re, sys\nwith open(sys.argv[1], "r", errors="ignore") as f:\n    for line in f:\n        m = re.search(r"version\\s+([0-9]+\\.[0-9]+\\.[0-9]+)", line)\n        if m:\n            print(m.group(1))\n            break\n`;
    } else {
      area.value = `#!/bin/bash\ngrep -m1 -oE 'version [0-9]+\\.[0-9]+\\.[0-9]+' "$1" | awk '{print $2}'\n`;
    }
  },

  populateVersionRuleServiceSelect(selectedService = "") {
    const sel = document.getElementById("version-rule-software");
    if (!sel) return;
    const cats = (this.categories && this.categories.length > 0)
      ? this.categories
      : [{ name: "Generic", remark: "通用 Linux 操作系统与底层硬件" }];
    let html = `<option value="">-- 请选择已定义的服务 --</option>`;
    let matched = false;
    cats.forEach(c => {
      if (!c || !c.name) return;
      const isSelected = selectedService && c.name.toLowerCase() === selectedService.toLowerCase();
      if (isSelected) matched = true;
      const label = c.remark ? `${c.name} (${c.remark})` : c.name;
      html += `<option value="${this.escape(c.name)}"${isSelected ? " selected" : ""}>${this.escape(label)}</option>`;
    });
    if (selectedService && !matched) {
      html += `<option value="${this.escape(selectedService)}" selected>${this.escape(selectedService)} (未在系统服务定义中)</option>`;
    }
    sel.innerHTML = html;
    sel.value = matched ? (cats.find(c => c && c.name && c.name.toLowerCase() === selectedService.toLowerCase())?.name || selectedService) : (selectedService || "");
  },

  openCreateVersionRuleModal() {
    document.getElementById("version-rule-modal-title").innerText = "🧩 添加软件版本识别规则";
    document.getElementById("version-rule-id").value = "";
    document.getElementById("version-rule-name").value = "";
    this.populateVersionRuleServiceSelect("");
    document.getElementById("version-rule-priority").value = "100";
    document.getElementById("version-rule-file-pattern").value = "**/version*,*release*";
    document.getElementById("version-rule-mode").value = "regex";
    document.getElementById("version-rule-regex").value = "";
    document.getElementById("version-rule-interpreter").value = "/bin/bash";
    document.getElementById("version-rule-timeout").value = "10";
    document.getElementById("version-rule-script").value = "";
    document.getElementById("version-rule-description").value = "";
    document.getElementById("version-rule-enabled").checked = true;
    this.onVersionRuleModeChange();
    this.openModal("modal-version-rule");
  },

  openEditVersionRuleModal(id) {
    const rule = (this.versionRules || []).find(r => r.id === id);
    if (!rule) return;
    document.getElementById("version-rule-modal-title").innerText = "✏️ 编辑软件版本识别规则";
    document.getElementById("version-rule-id").value = rule.id;
    document.getElementById("version-rule-name").value = rule.name || "";
    this.populateVersionRuleServiceSelect(rule.software || "");
    document.getElementById("version-rule-priority").value = rule.priority || 100;
    document.getElementById("version-rule-file-pattern").value = rule.file_pattern || "";
    document.getElementById("version-rule-mode").value = rule.parser_mode || "regex";
    document.getElementById("version-rule-regex").value = rule.regex_pattern || "";
    document.getElementById("version-rule-interpreter").value = rule.interpreter || "/bin/bash";
    document.getElementById("version-rule-timeout").value = rule.timeout_sec || 10;
    document.getElementById("version-rule-script").value = rule.script_content || "";
    document.getElementById("version-rule-description").value = rule.description || "";
    document.getElementById("version-rule-enabled").checked = rule.enabled !== false;
    this.onVersionRuleModeChange();
    this.openModal("modal-version-rule");
  },

  collectVersionRuleFormPayload() {
    return {
      name: document.getElementById("version-rule-name").value.trim(),
      software: document.getElementById("version-rule-software").value.trim(),
      priority: parseInt(document.getElementById("version-rule-priority").value, 10) || 100,
      file_pattern: document.getElementById("version-rule-file-pattern").value.trim(),
      parser_mode: document.getElementById("version-rule-mode").value || "regex",
      regex_pattern: document.getElementById("version-rule-regex").value.trim(),
      interpreter: document.getElementById("version-rule-interpreter").value || "/bin/bash",
      timeout_sec: parseInt(document.getElementById("version-rule-timeout").value, 10) || 10,
      script_content: document.getElementById("version-rule-script").value,
      description: document.getElementById("version-rule-description").value.trim(),
      enabled: document.getElementById("version-rule-enabled").checked,
    };
  },

  async submitVersionRule() {
    const id = document.getElementById("version-rule-id").value;
    const payload = this.collectVersionRuleFormPayload();
    if (!payload.name || !payload.software || !payload.file_pattern) {
      this.toast("请填写规则名称、选择服务名称与目标日志文件路径模式", "warning");
      return;
    }
    try {
      const url = id ? `/api/version-rules/${id}` : "/api/version-rules";
      const method = id ? "PUT" : "POST";
      const res = await this.api(url, method, payload);
      if (res.ok) {
        this.toast(id ? "版本识别规则已更新" : "版本识别规则已添加", "success");
        this.closeModal("modal-version-rule");
        this.loadVersionRules();
      } else {
        const errText = await res.text();
        this.toast("保存失败: " + errText, "error");
      }
    } catch (e) {
      this.toast("保存版本识别规则异常: " + e.message, "error");
    }
  },

  async toggleVersionRule(id, state) {
    const rule = (this.versionRules || []).find(r => r.id === id);
    if (!rule) return;
    const payload = Object.assign({}, rule, { enabled: state });
    try {
      const res = await this.api(`/api/version-rules/${id}`, "PUT", payload);
      if (res.ok) {
        this.toast(`版本规则已${state ? '启用' : '禁用'}`, "success");
        this.loadVersionRules();
      } else {
        this.toast("状态切换失败: " + (await res.text()), "error");
      }
    } catch (e) {
      this.toast("切换状态异常: " + e.message, "error");
    }
  },

  async deleteVersionRule(id) {
    const ok = await this.confirmModal({
      title: "删除软件版本识别规则",
      message: "确定要删除该软件版本识别规则吗？",
      description: "删除后新上传或重新识别的日志包将不再使用该规则提取版本。",
      type: "danger",
      confirmText: "删除规则",
      cancelText: "取消"
    });
    if (!ok) return;
    try {
      const res = await this.api(`/api/version-rules/${id}`, "DELETE");
      if (res.ok) {
        this.toast("版本识别规则已删除", "success");
        this.loadVersionRules();
      } else {
        this.toast("删除失败: " + (await res.text()), "error");
      }
    } catch (e) {
      this.toast("删除异常: " + e.message, "error");
    }
  },

  populateVersionTestSelect(selectedId = "") {
    const sel = document.getElementById("test-version-rule-select");
    if (!sel) return;
    sel.innerHTML = `<option value="">-- 使用当前表单配置 / 自定义临时规则 --</option>`;
    (this.versionRules || []).forEach(r => {
      const opt = document.createElement("option");
      opt.value = r.id;
      opt.textContent = `[${r.priority}] ${r.name} (${r.parser_mode})`;
      if (r.id === selectedId) opt.selected = true;
      sel.appendChild(opt);
    });
  },

  openTestVersionRuleModal() {
    this._tempVersionRuleForTest = null;
    this.populateVersionTestSelect((this.versionRules && this.versionRules[0]) ? this.versionRules[0].id : "");
    const resBox = document.getElementById("test-version-rule-result");
    if (resBox) {
      resBox.style.display = "none";
      resBox.innerHTML = "";
    }
    this.openModal("modal-version-rule-test");
  },

  openTestVersionRuleModalFromForm() {
    this._tempVersionRuleForTest = this.collectVersionRuleFormPayload();
    this.populateVersionTestSelect("");
    const resBox = document.getElementById("test-version-rule-result");
    if (resBox) {
      resBox.style.display = "none";
      resBox.innerHTML = "";
    }
    this.openModal("modal-version-rule-test");
  },

  async runVersionRuleTest() {
    const selId = document.getElementById("test-version-rule-select")?.value || "";
    let rule = null;
    if (selId) {
      rule = (this.versionRules || []).find(r => r.id === selId) || null;
    } else if (this._tempVersionRuleForTest) {
      rule = this._tempVersionRuleForTest;
    } else {
      rule = this.collectVersionRuleFormPayload();
    }
    if (!rule || !rule.file_pattern) {
      this.toast("请先选择已有规则或填写规则表单", "warning");
      return;
    }
    const samplePath = document.getElementById("test-version-sample-path")?.value.trim() || "";
    const sampleContent = document.getElementById("test-version-sample-content")?.value || "";
    const resBox = document.getElementById("test-version-rule-result");
    if (!resBox) return;
    resBox.style.display = "block";
    resBox.innerHTML = `<div style="padding: 10px; color: var(--text-muted);">⏳ 正在执行识别测试...</div>`;

    try {
      const res = await this.api("/api/version-rules/test", "POST", {
        rule,
        sample_path: samplePath,
        sample_content: sampleContent,
      });
      if (!res.ok) {
        resBox.innerHTML = `<div class="alert alert-danger" style="padding:10px;border-radius:6px;background:rgba(239,68,68,0.12);border:1px solid rgba(239,68,68,0.35);color:#fca5a5;">❌ 规则校验失败: ${this.escape(await res.text())}</div>`;
        return;
      }
      const data = await res.json();
      if (data.matched) {
        resBox.innerHTML = `<div style="padding:12px;border-radius:6px;background:rgba(16,185,129,0.12);border:1px solid rgba(16,185,129,0.35);color:#6ee7b7;">✅ 识别成功！文件路径已命中，提取版本号：<strong>${this.escape(data.version)}</strong></div>`;
      } else {
        const reason = data.error ? data.error : (data.file_matched ? "路径已命中，但未提取到版本号" : "目标日志路径未命中 file_pattern");
        resBox.innerHTML = `<div style="padding:12px;border-radius:6px;background:rgba(245,158,11,0.12);border:1px solid rgba(245,158,11,0.35);color:#fcd34d;">⚠️ 未识别到版本：${this.escape(reason)}</div>`;
      }
    } catch (e) {
      resBox.innerHTML = `<div style="padding:10px;color:#fca5a5;">❌ 请求异常: ${this.escape(e.message)}</div>`;
    }
  },

  });

  // 全局点击监听：点击下拉外部时收起服务分类下拉框
  if (!window._multiCatDropdownListenerBound) {
    window._multiCatDropdownListenerBound = true;
    document.addEventListener("click", e => {
      if (!e.target.closest(".multi-cat-select")) {
        document.querySelectorAll(".multi-cat-dropdown").forEach(d => d.style.display = "none");
        document.querySelectorAll(".multi-cat-trigger").forEach(t => t.classList.remove("active"));
      }
      if (!e.target.closest("#dropdown-rule-export-container")) {
        const menu = document.getElementById("rule-export-menu");
        if (menu) menu.style.display = "none";
      }
    });
  }
})();
