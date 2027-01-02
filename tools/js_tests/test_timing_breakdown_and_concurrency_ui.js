require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createFixture() {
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
      this._textContent = undefined;
      this._innerHTML = '';
      this.title = '';
      this.className = '';
      this.colSpan = 1;
      this.hidden = false;
      this.parent = null;
      this.classList = {
        classes: new Set(),
        add(c) { this.classes.add(c); },
        remove(c) { this.classes.delete(c); },
        contains(c) { return this.classes.has(c); },
        toggle(c, force) {
          if (force === undefined) {
            if (this.classes.has(c)) this.classes.delete(c); else this.classes.add(c);
          } else if (force) {
            this.classes.add(c);
          } else {
            this.classes.delete(c);
          }
        }
      };
    }
    setAttribute(k, v) { this.attributes.set(k, String(v)); }
    getAttribute(k) { return this.attributes.has(k) ? this.attributes.get(k) : null; }
    get innerHTML() { return this._innerHTML; }
    set innerHTML(v) { this._innerHTML = String(v); }
    get textContent() {
      if (this._textContent !== undefined) return this._textContent;
      if (this.children.length === 0) return this._innerHTML || '';
      return this.children.map(c => typeof c === 'string' ? c : (c.textContent || '')).join('');
    }
    set textContent(v) {
      this._textContent = String(v);
      this.children = [];
    }
    append(...nodes) {
      nodes.forEach(n => {
        if (n !== null && n !== undefined) {
          if (typeof n === 'object') n.parent = this;
          this.children.push(n);
        }
      });
    }
    replaceChildren(...nodes) {
      this._textContent = undefined;
      this.children = [];
      this.append(...nodes);
    }
    querySelectorAll(selector) {
      const results = [];
      const walk = node => {
        if (!node || typeof node !== 'object') return;
        const classes = (node.className || '').split(/\s+/).filter(Boolean);
        if (selector.startsWith('.') && classes.includes(selector.slice(1))) {
          results.push(node);
        } else if (node.tag === selector) {
          results.push(node);
        }
        (node.children || []).forEach(walk);
      };
      this.children.forEach(walk);
      return results;
    }
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
    scrollIntoView() {}
    addEventListener() {}
  }

  function getOrCreate(id) {
    if (!elements.has(id)) {
      const node = new Element();
      node.id = id;
      elements.set(id, node);
    }
    return elements.get(id);
  }

  const document = {
    activeElement: null,
    getElementById: id => getOrCreate(id),
    createElement: tag => new Element(tag),
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener() {}
  };

  const context = vm.createContext({
    window: { app: {} },
    document,
    console,
    setTimeout,
    clearTimeout,
    requestAnimationFrame: cb => cb(),
    Date
  });

  const rootDir = path.resolve(__dirname, '../..');
  vm.runInContext(fs.readFileSync(path.join(rootDir, 'internal/web/static/js/modules/multi_agent.js'), 'utf8'), context);
  vm.runInContext(fs.readFileSync(path.join(rootDir, 'internal/web/static/js/modules/squads.js'), 'utf8'), context);
  context.window.app.formatTaskDuration = () => ({ text: '-', rawText: '-', isRunning: false, ms: 0 });

  return { app: context.window.app, get: id => getOrCreate(id), rootDir, Element };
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
    if ((n.className || '').split(/\s+/).includes(cls)) out.push(n);
    (n.children || []).forEach(walk);
  };
  walk(node);
  return out;
}

async function run() {
  const { app, get, rootDir } = createFixture();
  const html = fs.readFileSync(path.join(rootDir, 'internal/web/static/index.html'), 'utf8');
  const css = fs.readFileSync(path.join(rootDir, 'internal/web/static/css/style.css'), 'utf8');

  // 1. HTML hooks, queued filter option, max=128, and 6 concurrency governance inputs
  assert.ok(html.includes('<option value="queued">📥 排队中</option>'), 'status filter must contain queued option');
  for (const id of [
    'ma-squad-task-timing',
    'ma-drawer-timing-section',
    'ma-drawer-timing-breakdown',
    'ma-global-max-running-jobs',
    'ma-global-max-queued-jobs',
    'ma-owner-max-active-jobs',
    'ma-builtin-max-concurrency',
    'ma-model-proxy-max-queue',
    'ma-throttle-wait-timeout-sec'
  ]) {
    const count = html.split(`id="${id}"`).length - 1;
    assert.equal(count, 1, `id="${id}" must appear exactly once in index.html, got ${count}`);
  }
  assert.ok(html.includes('id="ma-squad-max-concurrent-members" class="form-control" type="number" min="0" max="128"'), 'squad max concurrent members must allow up to 128');
  assert.ok(html.includes('id="ma-squad-max-concurrent-jobs" class="form-control" type="number" min="0" max="128"'), 'squad max concurrent jobs must allow up to 128');

  // 2. Semantic CSS classes present & no forbidden hardcoded dark surface colors
  for (const cls of ['.squad-status-pill.is-queued', '.ma-timing-card', '.ma-timing-mini', '.ma-run-timing-strip', '.ma-tb-seg-queue', '.ma-tb-seg-inference', '.ma-tb-seg-tool', '.ma-tb-seg-prep', '.ma-tb-seg-retry']) {
    assert.ok(css.includes(cls), `style.css must define ${cls}`);
  }
  assert.ok(!/#0b0f19|#0f172a|#131c31|#1e293b|#0b1120|rgba\(15,\s*23,\s*42/i.test(html), 'index.html must not contain hardcoded dark surface hexes');
  const cssAfterTokens = css.slice(css.indexOf('/* 布局结构 */'));
  assert.ok(!/#0b0f19|#0f172a|#131c31|#1e293b|#0b1120/i.test(cssAfterTokens), 'style.css after tokens must not contain hardcoded dark surface hexes');

  // 3. HTTP 429 friendly guidance + Retry-After parsing
  app.api = async () => ({
    ok: false,
    status: 429,
    headers: { get: name => (name === 'Retry-After' ? '15' : null) },
    text: async () => 'queue full'
  });
  await assert.rejects(
    () => app.multiAgentRequest('squad-tasks', 'POST', {}),
    err => {
      assert.equal(err.status, 429);
      assert.equal(err.retryAfterSec, 15);
      assert.ok(err.message.includes('15 秒'), `expected Retry-After seconds in message, got: ${err.message}`);
      assert.ok(err.message.includes('queue full'), `expected backend detail preserved, got: ${err.message}`);
      return true;
    }
  );

  app.api = async () => ({
    ok: false,
    status: 429,
    headers: { get: () => null },
    text: async () => '   '
  });
  await assert.rejects(
    () => app.multiAgentRequest('squad-tasks', 'POST', {}),
    err => {
      assert.equal(err.status, 429);
      assert.equal(err.retryAfterSec, undefined);
      assert.ok(err.message.includes('稍后重试'), `expected fallback 429 message, got: ${err.message}`);
      return true;
    }
  );

  // 4. renderSquadTasksTable: is-queued badge, 8 columns, mini-bar & tooltip
  const tbSample = {
    total_duration_ms: 120000,
    admission_queue_ms: 2000,
    stage_queue_wait_ms: 3000,
    queue_wait_ms: 5000,
    prep_ms: 4000,
    inference_ms: 90000,
    tool_ms: 16000,
    retry_overhead_ms: 5000,
    run_count: 2,
    failed_run_count: 1,
    inference_calls: 6,
    tool_calls: 8,
    dominant_phase: 'inference'
  };
  const queuedJob = {
    id: 'job-queued',
    title: 'Queued task',
    status: 'queued',
    created_at: '2026-12-28T01:00:00Z'
  };
  const timedJob = {
    id: 'job-timed',
    title: 'Timed task',
    status: 'done',
    duration_ms: 120000,
    created_at: '2026-12-28T01:00:00Z',
    updated_at: '2026-12-28T01:02:00Z',
    timing_breakdown: tbSample,
    squad: { name: 'SRE 小队' },
    issues: [{ id: 'root', kind: 'root', status: 'done' }]
  };
  app.renderSquadTasksTable([queuedJob, timedJob]);
  const tbody = get('ma-squad-tasks');
  assert.equal(tbody.children.length, 2);

  const rowQueued = tbody.children[0];
  assert.equal(rowQueued.children.length, 8, 'row must preserve 8 columns');
  const qPill = findByClass(rowQueued.children[0], 'is-queued')[0];
  assert.ok(qPill, 'queued job must render .squad-status-pill.is-queued');
  assert.ok(qPill.textContent.includes('排队中'), 'queued pill must display 排队中');
  assert.equal(findByClass(rowQueued.children[5], 'ma-timing-mini').length, 0, 'job without timing_breakdown must omit mini-bar');

  const rowTimed = tbody.children[1];
  assert.equal(rowTimed.children.length, 8, 'timed row must preserve 8 columns');
  const miniBars = findByClass(rowTimed.children[5], 'ma-timing-mini');
  assert.equal(miniBars.length, 1, 'timed job must render compact .ma-timing-mini');
  assert.ok(collectText(miniBars[0]).includes('推理'), 'mini-bar label must highlight dominant phase');
  assert.ok(rowTimed.children[5].children[0].title.includes('端到端五段耗时拆解'), 'durSpan tooltip must include timing breakdown');

  // Fingerprint reacts to timing_breakdown changes
  const fp1 = app.computeSquadTasksFingerprint([timedJob]);
  const fp2 = app.computeSquadTasksFingerprint([{ ...timedJob, timing_breakdown: { ...tbSample, dominant_phase: 'retry', retry_overhead_ms: 99000 } }]);
  assert.notEqual(fp1, fp2, 'computeSquadTasksFingerprint must include timing_breakdown summary');

  // 5. renderSquadTask & renderSquadContextDrawerMeta timing breakdown card
  app.renderSquadTask(timedJob);
  const detailTiming = get('ma-squad-task-timing');
  assert.equal(detailTiming.hidden, false, 'detail timing card must be visible when timing_breakdown present');
  assert.ok(collectText(detailTiming).includes('主耗时: 推理'), 'detail card must display dominant phase');
  assert.ok(collectText(detailTiming).includes('准入'), 'detail card must display admission/stage queue breakdown');

  app.renderSquadContextDrawerMeta(timedJob);
  assert.equal(get('ma-drawer-timing-section').hidden, false, 'drawer timing section must be visible');
  assert.ok(collectText(get('ma-drawer-timing-breakdown')).includes('端到端耗时拆解'), 'drawer must render timing card');

  app.renderSquadContextDrawerMeta(queuedJob);
  assert.equal(get('ma-drawer-timing-section').hidden, true, 'drawer timing section must hide when no timing data');

  // 6. renderMultiAgentMetricsRibbon dominant phase pill
  app.multiAgentWorkbenchView = 'board';
  app.renderMultiAgentMetricsRibbon({ ...timedJob, kind: 'squad', timing_breakdown: { ...tbSample, dominant_phase: 'queue', queue_wait_ms: 95000 } });
  const ribbonText = collectText(get('ma-metrics-ribbon'));
  assert.ok(ribbonText.includes('主耗时:') && ribbonText.includes('排队'), 'metrics ribbon must show dominant queue pill');
  assert.ok(get('ma-metrics-ribbon').children.some(p => p.className.includes('warning')), 'queue/retry dominant pill must use warning style');

  // 7. renderMultiAgentDetail: terminal & audit tabs show run timing strip, TTFT, prep tooltip, retry & 2 MB cap
  app.escape = v => String(v);
  app.applyTerminalFilter = (pre, raw) => { pre.textContent = raw; };
  app.extractDispatchedPrompt = () => '';
  app.getMultiRoundJourney = () => [];
  app.renderContextOperationVerification = () => {};
  const nearCapOutput = 'x'.repeat(1800 * 1024);
  app.multiAgentJob = {
    id: 'job-run-1',
    kind: 'squad',
    config: { agents: [{ id: 'a1', name: 'Expert' }] },
    issues: [
      { id: 'root', kind: 'root', title: 'Root', status: 'in_progress' },
      { id: 'i1', kind: 'squad_member', agent_id: 'a1', title: 'Stage 1', status: 'in_progress' }
    ],
    runs: [{
      id: 'run-1',
      issue_id: 'i1',
      status: 'running',
      runtime_id: 'rt-1',
      cleanup_status: 'cleaned',
      queue_wait_ms: 1200,
      output: nearCapOutput,
      timing: {
        prep_ms: 2500,
        skill_ms: 300,
        mcp_ms: 200,
        env_check_ms: 400,
        materialize_ms: 1100,
        session_ms: 500,
        inference_ms: 20000,
        first_chunk_ms: 850,
        inference_calls: 2,
        tool_ms: 4000,
        tool_calls: 3,
        retry_overhead_ms: 2000
      }
    }]
  };
  app.multiAgentDetailID = 'i1';
  app.multiAgentSelectedRunID = 'run-1';
  app.multiAgentInspectorTab = 'terminal';
  app.renderMultiAgentDetail(true);
  const termStrips = findByClass(get('ma-detail'), 'ma-run-timing-strip');
  assert.equal(termStrips.length, 1, 'terminal tab must render .ma-run-timing-strip');
  const termText = collectText(termStrips[0]);
  assert.ok(termText.includes('TTFT 850ms'), 'terminal strip must show TTFT');
  assert.ok(termText.includes('重试 2.0秒'), 'terminal strip must show retry overhead');
  assert.ok(termText.includes('KB / 2 MB'), 'terminal strip must show 2 MB retention indicator');
  assert.equal(findByClass(termStrips[0], 'is-warn').length, 1, 'near-2MiB output must highlight warning pill');
  assert.equal(findByClass(termStrips[0], 'is-retry').length, 1, 'retry overhead pill must use .is-retry style');
  const prepPill = termStrips[0].children.find(c => (c.textContent || '').includes('准备'));
  assert.ok(prepPill && prepPill.title.includes('物化'), 'prep pill tooltip must break down prep stages');

  app.multiAgentInspectorTab = 'audit';
  app.renderMultiAgentDetail(true);
  const auditStrips = findByClass(get('ma-detail'), 'ma-run-timing-strip');
  assert.equal(auditStrips.length, 1, 'audit tab must render .ma-run-timing-strip');
  assert.ok(collectText(get('ma-detail')).includes('KB / 2 MB'), 'audit log summary must show 2 MB retention cap');

  // 8. Concurrency governance config render & capture round-trip
  app.multiAgentConfig = {
    queue_timeout_sec: 600,
    global_max_running_jobs: 80,
    global_max_queued_jobs: 240,
    owner_max_active_jobs: 96,
    builtin_max_concurrency: 24,
    model_proxy_max_queue: 768,
    throttle_wait_timeout_sec: 3600
  };
  app.renderMultiAgentExpertList = () => {};
  app.renderMultiAgentSkills = () => {};
  app.renderAgentSquads = () => {};
  app.renderExtraSkillChoices = () => {};
  app.renderMultiAgentConfigState = () => {};
  app.syncDataAccessModeUI = () => {};
  app.validateLogPrefetchBudgets = () => {};

  app.renderMultiAgentConfig();
  assert.equal(Number(get('ma-global-max-running-jobs').value), 80);
  assert.equal(Number(get('ma-global-max-queued-jobs').value), 240);
  assert.equal(Number(get('ma-owner-max-active-jobs').value), 96);
  assert.equal(Number(get('ma-builtin-max-concurrency').value), 24);
  assert.equal(Number(get('ma-model-proxy-max-queue').value), 768);
  assert.equal(Number(get('ma-throttle-wait-timeout-sec').value), 3600);

  get('ma-global-max-running-jobs').value = '60';
  get('ma-global-max-queued-jobs').value = '0';
  get('ma-owner-max-active-jobs').value = '40';
  get('ma-builtin-max-concurrency').value = '12';
  get('ma-model-proxy-max-queue').value = '256';
  get('ma-throttle-wait-timeout-sec').value = '900';
  app.captureMultiAgentPolicy();
  assert.equal(app.multiAgentConfig.global_max_running_jobs, 60);
  assert.equal(app.multiAgentConfig.global_max_queued_jobs, 0);
  assert.equal(app.multiAgentConfig.owner_max_active_jobs, 40);
  assert.equal(app.multiAgentConfig.builtin_max_concurrency, 12);
  assert.equal(app.multiAgentConfig.model_proxy_max_queue, 256);
  assert.equal(app.multiAgentConfig.throttle_wait_timeout_sec, 900);

  console.log('✔ test_timing_breakdown_and_concurrency_ui.js passed');
}

run().catch(err => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
