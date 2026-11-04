require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function fixture() {
  const roots = new Map();
  const document = { activeElement: null };

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.value = '';
      this.textContent = '';
      this.innerHTML = '';
      this.className = '';
      this.hidden = false;
      this.parent = null;
      this.classList = {
        _set: new Set(),
        toggle(cls, val) {
          if (val === undefined) {
            if (this._set.has(cls)) this._set.delete(cls);
            else this._set.add(cls);
          } else if (val) {
            this._set.add(cls);
          } else {
            this._set.delete(cls);
          }
        },
        remove(cls) { this._set.delete(cls); },
        add(cls) { this._set.add(cls); },
        contains(cls) { return this._set.has(cls); }
      };
    }
    append(...nodes) {
      nodes.forEach(node => {
        if (typeof node === 'string') {
          const t = new Element('#text');
          t.textContent = node;
          t.parent = this;
          this.children.push(t);
        } else if (node) {
          node.parent = this;
          this.children.push(node);
        }
      });
    }
    replaceChildren(...nodes) {
      this.children.forEach(c => { if (c) c.parent = null; });
      this.children = [];
      this.append(...nodes);
    }
    scrollIntoView() { this.scrolled = true; }
    querySelectorAll(selector) {
      const match = [];
      const traverse = (n) => {
        if (selector.startsWith('.') && n.className && n.className.includes(selector.slice(1))) {
          match.push(n);
        }
        (n.children || []).forEach(traverse);
      };
      traverse(this);
      return match;
    }
  }

  const find = (node, id) => {
    if (node.id === id) return node;
    for (const child of node.children || []) {
      const res = find(child, id);
      if (res) return res;
    }
    return null;
  };

  document.getElementById = id => {
    for (const root of roots.values()) {
      const res = find(root, id);
      if (res) return res;
    }
    return null;
  };
  document.createElement = tag => new Element(tag);
  document.createTextNode = text => {
    const el = new Element('#text');
    el.textContent = text;
    return el;
  };
  document.querySelectorAll = (selector) => {
    const match = [];
    roots.forEach(root => {
      match.push(...root.querySelectorAll(selector));
    });
    return match;
  };
  document.querySelector = (selector) => {
    const res = document.querySelectorAll(selector);
    return res[0] || null;
  };

  [
    'ma-acceptance-card', 'ma-acceptance-status', 'ma-acceptance-summary-stats',
    'ma-acceptance-body', 'ma-acceptance-items', 'ma-acceptance-toggle-icon', 'btn-toggle-acceptance',
    'ma-final-diagnosis-panel', 'ma-final-diagnosis-body', 'ma-final-verdict-badge',
    'ma-detail', 'ma-selected-issue-title', 'ma-selected-issue-badges',
    'ma-tab-count-thread', 'ma-tab-count-evidence', 'ma-tab-count-audit', 'ma-tab-count-terminal',
    'ma-guidance-input', 'ma-guidance-card', 'ma-issues', 'ma-view', 'ma-cancel', 'btn-ma-delete-job',
    'ma-dag-ribbon', 'ma-dag-nodes', 'ma-dag-flow-summary',
    'ma-job-select', 'diag-modal-title', 'ma-current-label', 'ma-dag-label',
    'ma-guidance-title', 'ma-guidance-description', 'ma-guidance-submit', 'ma-guidance-list',
    'ma-squad-resume-workbench', 'ma-inspector-panel', 'ma-inspector-header'
  ].forEach(id => {
    const node = new Element();
    node.id = id;
    roots.set(id, node);
  });

  const context = vm.createContext({
    window: { app: {} },
    document,
    console,
    setTimeout,
    clearTimeout,
    requestAnimationFrame: cb => cb()
  });

  for (const name of ['multi_agent', 'squads']) {
    vm.runInContext(
      fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${name}.js`), 'utf8'),
      context
    );
  }

  const app = context.window.app;
  app.escape = val => String(val || '');
  app.getAgentAvatar = () => '🤖';
  app.formatMarkdown = text => `<div class="rendered-markdown">${text}</div>`;
  app.showNotification = () => {};
  app.copyToClipboard = async () => true;
  app.openModal = () => {};
  app.switchDiagnosisTab = () => {};

  return { app, document, get: id => document.getElementById(id) };
}

async function testAcceptanceCardCollapsible() {
  const { app, get } = fixture();
  const job = {
    id: 'squad-job-1',
    kind: 'squad',
    acceptance: {
      status: 'passed',
      criteria: [
        { id: 'OS-A1', description: '排查 CPU 和内存', verification: 'vmstat 验证' },
        { id: 'OS-A2', description: '排查 磁盘 IO', verification: 'iostat 验证' }
      ],
      checks: [
        { criterion_id: 'OS-A1', status: 'passed', reason: '无 OOM 无 swap' },
        { criterion_id: 'OS-A2', status: 'passed', reason: '无 IO hang' }
      ]
    }
  };

  // 1. Initial render: Acceptance card visible, body collapsed by default
  app.renderSquadAcceptance(job);
  assert.equal(get('ma-acceptance-card').hidden, false, 'Acceptance card should be visible for squad');
  assert.equal(get('ma-acceptance-body').style.display, 'none', 'Acceptance body should default to collapsed (display: none)');
  assert.equal(get('ma-acceptance-toggle-icon').textContent, '▸', 'Toggle icon should be collapsed indicator ▸');
  assert.equal(get('btn-toggle-acceptance').textContent, '展开详情', 'Button should read 展开详情');
  assert.match(get('ma-acceptance-summary-stats').textContent, /2\/2 项准则通过/, 'Summary stats should show passed/total count');
  assert.equal(get('ma-acceptance-status').textContent, '验收通过');

  // 2. Toggle to expand
  app.toggleSquadAcceptanceCard();
  assert.equal(get('ma-acceptance-body').style.display, 'block', 'Acceptance body should be block after toggle');
  assert.equal(get('ma-acceptance-toggle-icon').textContent, '▾', 'Toggle icon should be expanded indicator ▾');
  assert.equal(get('btn-toggle-acceptance').textContent, '收起', 'Button should read 收起');

  // 3. Re-render preserves expansion state
  app.renderSquadAcceptance(job);
  assert.equal(get('ma-acceptance-body').style.display, 'block', 'Acceptance body should stay expanded on re-render');
  assert.equal(get('btn-toggle-acceptance').textContent, '收起');

  // 4. Toggle back to collapsed
  app.toggleSquadAcceptanceCard();
  assert.equal(get('ma-acceptance-body').style.display, 'none', 'Acceptance body should collapse back');
  assert.equal(get('btn-toggle-acceptance').textContent, '展开详情');
  console.log('✔ testAcceptanceCardCollapsible passed');
}

async function testFinalDiagnosisLayoutPrioritizesReport() {
  const { app, get } = fixture();
  const job = {
    id: 'squad-job-final',
    kind: 'squad',
    status: 'done',
    config: {
      agents: [{ id: 'agent-leader', name: 'SRE 首席排障专家' }]
    },
    issues: [
      {
        id: 'issue-leader',
        kind: 'squad_leader',
        title: '全流程终审与交付',
        agent_id: 'agent-leader',
        status: 'done',
        completed_at: new Date().toISOString(),
        result: {
          summary: '系统层未见异常，触发点为人工执行 cm_handle.sh stop',
          report: '### 深度综合诊断报告\n\n1. 根因确认为外部停止脚本触发。\n2. 存储未自动恢复属内部 SPDK 配置问题。',
          root_cause_component: 'dsware_osd',
          verdict: 'root_cause_found',
          acceptance_checks: [
            { criterion_id: 'C1', status: 'passed', reason: '指标正常' }
          ],
          suggested_actions: [
            { title: '核实操作审计', description: '检查 pts/0 登录记录', risk_level: 'low' }
          ]
        }
      }
    ]
  };

  app.renderMultiAgentFinalDiagnosis(job);
  assert.equal(get('ma-final-diagnosis-panel').style.display, 'block');
  assert.equal(get('ma-final-verdict-badge').textContent, '🎯 核心根因已确证');

  const bodyChildren = get('ma-final-diagnosis-body').children;
  assert.ok(bodyChildren.length >= 3, 'Body should contain summary, report, actions/checks');

  // Executive summary callout comes first
  assert.ok(bodyChildren[0].className.includes('ma-final-summary-callout'), 'First section is executive summary');
  // Markdown Report comes immediately second
  assert.ok(bodyChildren[1].className.includes('ma-final-report-markdown'), 'Second section is full Markdown report');
  assert.ok(bodyChildren[1].innerHTML.includes('rendered-markdown'), 'Report is formatted as Markdown');

  // Acceptance checks is an enclosed <details> element
  const detailsElement = bodyChildren.find(c => c.tag === 'details');
  assert.ok(detailsElement, 'Acceptance checks should be wrapped inside a details element');
  assert.ok(detailsElement.innerHTML.includes('查看验收准则核验记录'), 'Details summary text should indicate audit check history');
  console.log('✔ testFinalDiagnosisLayoutPrioritizesReport passed');
}

async function testStageDetailClickAndFindingsTab() {
  const { app, get } = fixture();
  const completedIssue = {
    id: 'issue-os',
    kind: 'task',
    title: 'OS 层诊断',
    agent_id: 'agent-os',
    status: 'done',
    completed_at: new Date().toISOString(),
    result: {
      summary: 'OS诊断阶段完成：系统层各项指标健康，无 IO hang 与 OOM。',
      report: '### 详细阶段报告\n\n- OOM: 0\n- Hung Task: 0\n- vmstat: wa=0, si/so=0',
      root_cause_component: 'OS_Kernel'
    }
  };

  app.multiAgentJob = {
    id: 'squad-job-stages',
    kind: 'squad',
    status: 'in_progress',
    config: {
      agents: [{ id: 'agent-os', name: 'Linux 专家' }]
    },
    issues: [completedIssue],
    runs: []
  };

  // 1. DAG Ribbon renders completed node
  app.renderMultiAgentDAGRibbon(app.multiAgentJob);
  const nodes = get('ma-dag-nodes').children;
  assert.equal(nodes.length, 1);

  // 2. Click completed node -> inspectorTab automatically switches to "findings"
  app.multiAgentInspectorTab = 'thread';
  app.multiAgentUserTabSelected = false;
  nodes[0].onclick();

  assert.equal(app.multiAgentDetailID, 'issue-os');
  assert.equal(app.multiAgentInspectorTab, 'findings', 'Clicking completed stage issue must switch directly to findings tab');
  assert.equal(app.multiAgentUserTabSelected, true, 'User tab selection flag should be set');

  // 3. Render findings tab -> renders rich Markdown report with summary callout
  app.renderMultiAgentDetail(true);
  const detail = get('ma-detail');
  const renderedHtml = detail.innerHTML || '';
  const renderedMarkdown = detail.querySelectorAll('.ma-stage-report-markdown');
  assert.ok(renderedMarkdown.length > 0 || renderedHtml.includes('rendered-markdown'), 'Detailed stage report must be rendered with Markdown');
  console.log('✔ testStageDetailClickAndFindingsTab passed');
}

async function main() {
  await testAcceptanceCardCollapsible();
  await testFinalDiagnosisLayoutPrioritizesReport();
  await testStageDetailClickAndFindingsTab();
  console.log('All squad diagnosis UI SRE redesign tests passed successfully!');
}

main().catch(err => {
  console.error(err);
  process.exit(1);
});
