require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function makeClassList() {
  const classes = new Set();
  return {
    add(...names) { names.forEach(n => classes.add(n)); },
    remove(...names) { names.forEach(n => classes.delete(n)); },
    contains(n) { return classes.has(n); },
    toggle(n, force) {
      if (force === undefined) {
        if (classes.has(n)) classes.delete(n);
        else classes.add(n);
      } else if (force) classes.add(n);
      else classes.delete(n);
    }
  };
}

function createSandbox(files) {
  const elements = new Map();

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.id = '';
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.attributes = new Map();
      this.value = '';
      this.checked = false;
      this.selected = false;
      this.hidden = false;
      this.open = false;
      this.disabled = false;
      this.type = '';
      this.className = '';
      this.title = '';
      this.scrollTop = 0;
      this.scrollHeight = 800;
      this.clientHeight = 200;
      this.scrolledIntoView = false;
      this._textContent = undefined;
      this._innerHTML = '';
      this.classList = makeClassList();
    }
    setAttribute(k, v) { this.attributes.set(k, String(v)); }
    getAttribute(k) { return this.attributes.get(k); }
    get options() { return this.children.filter(c => c.tag === 'option'); }
    get selectedOptions() { return this.options.filter(c => c.selected); }
    get innerHTML() { return this._innerHTML; }
    set innerHTML(v) { this._innerHTML = String(v); }
    get textContent() {
      if (this._textContent !== undefined) return this._textContent;
      if (this.children.length === 0) return this._innerHTML || '';
      return this.children.map(c => (typeof c === 'string' ? c : c.textContent || '')).join('');
    }
    set textContent(v) {
      this._textContent = String(v);
      this.children = [];
    }
    append(...nodes) {
      nodes.forEach(n => {
        if (n !== null && n !== undefined) {
          this.children.push(n);
          if (typeof n === 'object' && n.id) elements.set(n.id, n);
        }
      });
    }
    replaceChildren(...nodes) {
      this._textContent = undefined;
      this.children = [];
      this.append(...nodes);
    }
    querySelectorAll(selector) {
      const out = [];
      const walk = node => {
        if (!node || typeof node !== 'object') return;
        const classes = String(node.className || '').split(/\s+/).filter(Boolean);
        if (selector.startsWith('.') && classes.includes(selector.slice(1))) out.push(node);
        else if (node.tag === selector) out.push(node);
        (node.children || []).forEach(walk);
      };
      this.children.forEach(walk);
      return out;
    }
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
    scrollIntoView() { this.scrolledIntoView = true; }
    focus() {}
  }

  const get = id => {
    if (!elements.has(id)) {
      const node = new Element('div');
      node.id = id;
      elements.set(id, node);
    }
    return elements.get(id);
  };

  const context = vm.createContext({
    window: { app: { currentUser: { role: 'admin' }, token: 'tok', hasPermission: () => true }, location: { origin: 'https://logs.example.com' } },
    document: {
      getElementById: id => get(id),
      createElement: tag => new Element(tag),
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener() {}
    },
    URLSearchParams,
    AbortController,
    console,
    setTimeout: () => 0,
    clearTimeout: () => {},
    setInterval: () => 0,
    clearInterval: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    Date
  });

  const rootDir = path.resolve(__dirname, '../..');
  files.forEach(rel => {
    vm.runInContext(fs.readFileSync(path.join(rootDir, rel), 'utf8'), context);
  });
  return { app: context.window.app, get, rootDir };
}

function collectText(node) {
  if (!node) return '';
  if (typeof node === 'string') return node;
  if (node._textContent !== undefined) return node._textContent;
  return (node._innerHTML || '') + (node.children || []).map(collectText).join(' ');
}

function findByClass(node, cls) {
  const out = [];
  const walk = n => {
    if (!n || typeof n !== 'object') return;
    if (String(n.className || '').split(/\s+/).includes(cls)) out.push(n);
    (n.children || []).forEach(walk);
  };
  walk(node);
  return out;
}

async function run() {
  // ------------------------------------------------------------------
  // 1. Task artifacts & timing breakdown placement + direct focus
  // ------------------------------------------------------------------
  const { app: maApp, get: maGet, rootDir } = createSandbox([
    'internal/web/static/js/modules/multi_agent.js',
    'internal/web/static/js/modules/squads.js'
  ]);
  const html = fs.readFileSync(path.join(rootDir, 'internal/web/static/index.html'), 'utf8');
  const css = fs.readFileSync(path.join(rootDir, 'internal/web/static/css/style.css'), 'utf8');
  const sysLogsSrc = fs.readFileSync(path.join(rootDir, 'internal/web/static/js/modules/system_logs.js'), 'utf8');

  for (const id of [
    'ma-wb-report-artifacts',
    'ma-wb-solo-artifacts',
    'ma-squad-member-profiles-badge',
    'ma-squad-dispatch-policy-badge',
    'ma-squad-routing-rules-badge',
    'ma-squad-blueprints-badge',
    'ma-squad-preview-badge',
    'ma-squad-dispatch-mode-hint',
    'ma-squad-task-overrides-badge',
    'syslogs-exec-filter-input',
    'syslogs-exec-jump-bottom-btn'
  ]) {
    assert.equal(html.split(`id="${id}"`).length - 1, 1, `index.html must contain unique id="${id}"`);
  }

  // Verify outer drawer timing title no longer repeats inner card heading.
  assert.ok(html.includes('⏱️ 执行性能与耗时分析'), 'drawer outer timing title should be deduplicated');
  assert.ok(!html.includes('⏱️ 端到端五段耗时拆解 (Timing Breakdown)'), 'duplicate outer timing title must be removed');
  assert.ok(css.includes('.ma-drawer-section-highlight'), 'highlight CSS class must exist');
  assert.ok(css.includes('.ma-squad-pick-chip.is-excluded'), 'chip picker excluded state CSS must exist');

  // Squad final report panel surfaces finalized artifacts directly.
  const squadJob = {
    id: 'job-sq-art',
    kind: 'squad',
    status: 'done',
    squad: { name: 'SRE 小队' },
    timing_breakdown: { queue_wait_ms: 1000, inference_ms: 5000, dominant_phase: 'inference' },
    issues: [
      { id: 'root', kind: 'root', status: 'done', result: { summary: 'done', verdict: 'supported', report: '### 报告内容' } }
    ],
    artifacts: [
      { id: 'a1', filename: 'osd_latency.csv', file_type: 'table', description: 'OSD 延迟明细', size_bytes: 1024, status: 'finalized' }
    ]
  };
  maApp.escape = s => String(s || '');
  maApp.renderMultiAgentFinalDiagnosis(squadJob);
  assert.equal(maGet('ma-wb-report-artifacts').hidden, false, 'final report panel must display artifacts');
  assert.ok(collectText(maGet('ma-wb-report-artifacts')).includes('osd_latency.csv'));

  // openSquadContextDrawer(tab, focusSectionId) scrolls and highlights target section.
  maApp.multiAgentJob = squadJob;
  maApp.openSquadContextDrawer('directives', 'ma-drawer-artifacts-section');
  assert.equal(maGet('ma-drawer-artifacts-section').scrolledIntoView, true, 'drawer focusSectionId must scroll target into view');
  assert.equal(maGet('ma-drawer-artifacts-section').classList.contains('ma-drawer-section-highlight'), true, 'drawer focusSectionId must apply highlight class');

  // Solo workbench places artifacts AFTER expert turns inside the scrollable thread,
  // emits a clickable jump badge in meta, compacts composer, and keeps completed reports scrolled to top.
  const threadStart = html.indexOf('id="ma-wb-solo-chat-thread"');
  const turnsIdx = html.indexOf('id="ma-wb-solo-chat-turns"');
  const soloArtIdx = html.indexOf('id="ma-wb-solo-artifacts"');
  const composerIdx = html.indexOf('id="ma-wb-solo-composer"');
  assert.ok(threadStart > 0 && turnsIdx > threadStart && soloArtIdx > turnsIdx && soloArtIdx < composerIdx,
    'ma-wb-solo-artifacts must sit inside #ma-wb-solo-chat-thread AFTER #ma-wb-solo-chat-turns and BEFORE composer');
  assert.ok(/id="ma-wb-solo-composer-input"[^>]*rows="2"/.test(html),
    'solo composer textarea must default to rows="2" to maximize reply reading area');
  assert.ok(css.includes('.ma-solo-chat-turns'), 'style.css must define .ma-solo-chat-turns');
  assert.ok(css.includes('.ma-solo-artifacts-mount'), 'style.css must define .ma-solo-artifacts-mount');
  assert.ok(css.includes('.ma-solo-artifacts-jump-badge'), 'style.css must define .ma-solo-artifacts-jump-badge');
  assert.ok(css.includes('max-width: min(1200px, 100%);'), 'style.css must widen solo reply reading area');

  const soloJob = {
    id: 'job-solo-art',
    kind: 'solo',
    status: 'done',
    direct_agent_id: 'lead',
    issues: [{ id: 'root', kind: 'root', status: 'done', result: { report: '## 根因分析\n完整专家结论正文' } }],
    solo_turns: [{ turn: 1, issue_id: 'root', status: 'done', prompt: '请排查', report: '## 根因分析\n完整专家结论正文' }],
    artifacts: [
      { id: 's1', filename: 'check.sh', file_type: 'script', description: '巡检脚本', size_bytes: 512, status: 'finalized' }
    ]
  };
  const soloThread = maGet('ma-wb-solo-chat-thread');
  soloThread.dataset = {};
  soloThread.scrollHeight = 1200;
  soloThread.clientHeight = 480;
  soloThread.scrollTop = 999;
  maApp.renderSoloChatPanel(soloJob, 'ma-wb-solo');
  assert.equal(maGet('ma-wb-solo-artifacts').hidden, false, 'Solo workbench must display finalized artifacts');
  assert.ok(collectText(maGet('ma-wb-solo-artifacts')).includes('check.sh'));
  assert.ok(maGet('ma-wb-solo-chat-turns').innerHTML.includes('完整专家结论正文'), 'expert reply must render into #ma-wb-solo-chat-turns');
  assert.ok(maGet('ma-wb-solo-chat-meta').innerHTML.includes('ma-solo-artifacts-jump-badge') && maGet('ma-wb-solo-chat-meta').innerHTML.includes('附件 1'),
    'solo header meta must show clickable attachment jump badge');
  assert.equal(soloThread.scrollTop, 0, 'opening an already-completed solo report must keep scrollTop at 0 so user reads from top');

  // Sending a follow-up turn scrolls down to show the new turn.
  const soloJobTurn2 = {
    ...soloJob,
    solo_turns: [
      ...soloJob.solo_turns,
      { turn: 2, issue_id: 't2', status: 'running', prompt: '继续追问' }
    ]
  };
  maApp.renderSoloChatPanel(soloJobTurn2, 'ma-wb-solo');
  assert.equal(soloThread.scrollTop, soloThread.scrollHeight, 'adding a follow-up turn must scroll thread to bottom');

  maApp.renderMultiAgentMetricsRibbon(soloJob);
  const soloArtPill = findByClass(maGet('ma-metrics-ribbon'), 'ma-metric-pill').find(p => collectText(p).includes('生成文件'));
  assert.ok(soloArtPill && typeof soloArtPill.onclick === 'function', 'Solo artifact pill should be clickable');
  soloArtPill.onclick();
  assert.equal(maGet('ma-wb-solo-artifacts').scrolledIntoView, true, 'clicking Solo artifact pill must scroll to Solo artifacts');
  assert.equal(maGet('ma-wb-solo-artifacts').classList.contains('ma-drawer-section-highlight'), true, 'scrollToSoloArtifacts must highlight artifacts mount');

  // ------------------------------------------------------------------
  // 2. Squad dispatch config UX mental model
  // ------------------------------------------------------------------
  assert.ok(!html.includes('请勿在调度规则中要求首轮绕过规划直接分派'), 'contradictory squad instructions hint must be replaced');
  assert.ok(html.includes('自动跳过首轮规划'), 'updated squad instructions hint must explain blueprint/criteria override');

  maApp.openModal = () => {};
  maApp.closeModal = () => {};
  maApp.multiAgentConfig = {
    agents: [
      { id: 'lead', name: '队长' },
      { id: 'osd', name: 'OSD 专家' },
      { id: 'net', name: '网络专家' }
    ],
    squads: [{
      id: 'sq-ux',
      name: 'UX 小队',
      workflow_type: 'diagnostic',
      leader_agent_id: 'lead',
      member_ids: ['lead', 'osd', 'net'],
      routing_rules: [{ id: 'r1', name: '规则1', enabled: true, priority: 10, target_agent_ids: ['osd'] }],
      stage_blueprints: []
    }],
    skills: []
  };
  await maApp.editAgentSquad('sq-ux');
  assert.match(maGet('ma-squad-routing-rules-badge').textContent, /1 条启用 \/ 共 1 条/);
  assert.equal(maGet('ma-squad-blueprints-badge').textContent, '未配置');

  // Mode hint warns when blueprint_strict is chosen without blueprints.
  maGet('ma-squad-dispatch-mode').value = 'blueprint_strict';
  maApp.onSquadDispatchPolicyChange();
  assert.match(maGet('ma-squad-dispatch-mode-hint').textContent, /未配置任何「预设阶段流水线蓝图」/);
  assert.equal(maGet('ma-squad-dispatch-mode-hint').classList.contains('is-warn'), true);

  // Rule checkboxes must NOT use form-control.
  for (const id of ['ma-sq-rule-en-0', 'ma-sq-rule-enforce-0', 'ma-sq-rule-solo-0']) {
    assert.ok(!String(maGet(id).className || '').includes('form-control'), `${id} checkbox must not use form-control`);
  }

  // Member chips enforce mutual exclusion between target and exclude inputs.
  const pickChips = findByClass(maGet('ma-squad-routing-rules-list'), 'ma-squad-pick-chip');
  // 3 members * 2 pickers (target + exclude) => index 1 is target osd, index 4 is exclude osd.
  assert.equal(pickChips.length, 6, 'expected target and exclude chips for 3 members');
  assert.equal(maGet('ma-sq-rule-targets-0').value, 'osd');
  pickChips[4].onclick(); // exclude osd -> must remove osd from targets
  assert.equal(maGet('ma-sq-rule-excludes-0').value, 'osd');
  assert.equal(maGet('ma-sq-rule-targets-0').value, '');

  // Task launch modal required/excluded checkboxes enforce mutual exclusion and update badge.
  maGet('ma-squad-task-squad').value = 'sq-ux';
  maApp.onSquadTaskSquadChange();
  assert.equal(maGet('ma-squad-task-overrides-badge').textContent, '跟随小队默认');
  const reqOsd = maGet('ma-cb-req-agent-osd');
  const exOsd = maGet('ma-cb-ex-agent-osd');
  reqOsd.checked = true;
  reqOsd.onchange();
  assert.equal(maGet('ma-squad-task-overrides-badge').textContent, '已设置 1 项覆盖');
  exOsd.checked = true;
  exOsd.onchange();
  assert.equal(reqOsd.checked, false, 'checking exclude must uncheck require');
  assert.equal(exOsd.checked, true);
  assert.equal(maGet('ma-squad-task-overrides-badge').textContent, '已设置 1 项覆盖');

  // ------------------------------------------------------------------
  // 3. System Logs Center UX & non-blocking confirmModal compliance
  // ------------------------------------------------------------------
  assert.ok(html.includes('syslogs-subtabs-group'), 'in-page tabs must be grouped separately');
  assert.ok(html.includes('syslogs-external-links'), 'external Audit Center links must be visually separated');
  assert.ok(html.includes('syslogs-toolbar-divider'), 'toolbar must separate local clear and server clear');
  assert.ok(html.includes('syslogs-btn-danger'), 'server clear button must carry danger style');
  assert.ok(sysLogsSrc.includes('this.confirmModal('), 'clearSystemLogBuffer must prefer non-blocking confirmModal');

  const { app: logApp, get: logGet } = createSandbox(['internal/web/static/js/modules/system_logs.js']);
  let confirmOpts = null;
  logApp.confirmModal = async opts => { confirmOpts = opts; return false; };
  await logApp.clearSystemLogBuffer();
  assert.ok(confirmOpts && confirmOpts.type === 'danger', 'clearSystemLogBuffer must invoke danger confirmModal');

  // Filtered-empty state shows reset action instead of misleading waiting text.
  logApp.logsExecLines = [{ kind: 'normal', text: 'hello world' }];
  logApp.logsExecFilter = 'nonexistent';
  logApp.renderExecutorLogStream();
  assert.match(logGet('syslogs-exec-terminal').innerHTML, /当前过滤条件下无匹配日志/);
  assert.match(logGet('syslogs-exec-terminal').innerHTML, /resetExecutorLogFilters/);
  logApp.resetExecutorLogFilters();
  assert.equal(logApp.logsExecFilter, '');
  assert.match(logGet('syslogs-exec-terminal').innerHTML, /hello world/);

  // Top stream KPI syncs with executor stream state.
  logApp.logsSubTab = 'executors';
  logApp.logsExecPaused = false;
  logApp.logsExecStatus = 'running';
  logApp.updateExecutorHeader();
  assert.equal(logGet('logs-kpi-stream-label').textContent, '执行器实时中');
  logApp.logsExecPaused = true;
  logApp.updateExecutorHeader();
  assert.equal(logGet('logs-kpi-stream-label').textContent, '执行器已暂停');

  // Executor scroll jump-to-bottom button toggles cleanly.
  const execTerm = logGet('syslogs-exec-terminal');
  execTerm.scrollTop = 0;
  execTerm.scrollHeight = 1000;
  execTerm.clientHeight = 300;
  logApp.onExecutorLogScroll(execTerm);
  assert.equal(logGet('syslogs-exec-jump-bottom-btn').style.display, 'inline-flex');
  logApp.jumpExecutorLogsToBottom();
  assert.equal(logGet('syslogs-exec-jump-bottom-btn').style.display, 'none');

  // copyExecutorLogText delegates to app.copyToClipboard.
  let copiedLog = '';
  logApp.copyToClipboard = async txt => { copiedLog = txt; return true; };
  await logApp.copyExecutorLogText();
  assert.equal(copiedLog, 'hello world');

  // Solo deliverable renders full Markdown (via core.js formatMarkdown) instead of minimal stub.
  const { app: mdApp } = createSandbox([
    'internal/web/static/js/modules/core.js',
    'internal/web/static/js/modules/squads.js'
  ]);
  const sampleReport = [
    '# 抓包丢包诊断报告',
    '',
    '## 结论',
    '**根因**为 *rx_discards_phy* 计数器增长，<script>alert(1)</script>',
    '',
    '### 证据表',
    '| 编号 | 现象 |',
    '| --- | --- |',
    '| E1 | rx_dropped +120 |',
    '',
    '#### 建议动作',
    '1. 核查网卡 Ring Buffer',
    '- 执行 `ethtool -g eth0`',
    '',
    '> 注：仅基于现场日志判断',
    '',
    '---',
    '',
    '```bash',
    'ethtool -S eth0 | grep discard',
    '```'
  ].join('\n');
  const renderedMd = mdApp.renderSoloDeliverableHtml(sampleReport);
  assert.ok(renderedMd.includes('<h2') && renderedMd.includes('抓包丢包诊断报告'), 'H1 must render as heading');
  assert.ok(renderedMd.includes('<h3') && renderedMd.includes('结论'), 'H2 must render as heading');
  assert.ok(renderedMd.includes('<h4') && renderedMd.includes('证据表'), 'H3 must render as heading');
  assert.ok(renderedMd.includes('<h5') && renderedMd.includes('建议动作'), 'H4 must render as heading');
  assert.ok(renderedMd.includes('<table') && renderedMd.includes('<th') && renderedMd.includes('rx_dropped +120'), 'Markdown table must render as HTML table');
  assert.ok(renderedMd.includes('<strong>根因</strong>'), 'bold text must render');
  assert.ok(renderedMd.includes('<em>rx_discards_phy</em>'), 'italic text must render');
  assert.ok(renderedMd.includes('<li value="1"') && renderedMd.includes('list-style-type: decimal'), 'ordered list must render');
  assert.ok(renderedMd.includes('list-style-type: disc'), 'bullet list must render');
  assert.ok(renderedMd.includes('<blockquote'), 'blockquote must render');
  assert.ok(renderedMd.includes('<hr '), 'horizontal rule must render');
  assert.ok(renderedMd.includes('<pre ') && renderedMd.includes('class="language-bash"'), 'fenced code block must render');
  assert.ok(!renderedMd.includes('<script>alert(1)</script>') && renderedMd.includes('&lt;script&gt;'), 'raw HTML must be escaped against XSS');

  console.log('PASS: test_recent_ui_mental_model_audit.js');
}

run().catch(err => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
