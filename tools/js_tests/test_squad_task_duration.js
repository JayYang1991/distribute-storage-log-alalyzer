require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createDOMFixture() {
  const elements = new Map();

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.value = '';
      this._textContent = undefined;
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
    get textContent() {
      if (this._textContent !== undefined) return this._textContent;
      if (this.children.length === 0) return '';
      return this.children.map(c => typeof c === 'string' ? c : (c.textContent || '')).join('');
    }
    set textContent(v) {
      this._textContent = v;
      if (this.children.length > 0) {
        this.children = [];
      }
    }
    append(...nodes) {
      nodes.forEach(node => {
        if (node) {
          node.parent = this;
          this.children.push(node);
        }
      });
    }
    replaceChildren(...nodes) {
      this._textContent = undefined;
      this.children.forEach(node => { node.parent = null; });
      this.children = [];
      nodes.forEach(node => {
        if (node) {
          node.parent = this;
          this.children.push(node);
        }
      });
    }
    scrollIntoView() { this.scrolled = true; }
  }

  function getOrCreateElement(id) {
    if (!elements.has(id)) {
      const el = new Element();
      el.id = id;
      elements.set(id, el);
    }
    return elements.get(id);
  }

  const document = {
    activeElement: null,
    getElementById(id) {
      return getOrCreateElement(id);
    },
    createElement(tag) {
      return new Element(tag);
    },
    querySelector() { return null; },
    querySelectorAll() { return []; }
  };

  const context = vm.createContext({
    window: { app: {} },
    document,
    console,
    localStorage: { getItem: () => '', setItem: () => {}, removeItem: () => {} },
    setTimeout,
    clearTimeout,
    Date
  });

  // Load modules
  const corePath = path.join(__dirname, '../../internal/web/static/js/modules/core.js');
  const multiAgentPath = path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js');
  const squadsPath = path.join(__dirname, '../../internal/web/static/js/modules/squads.js');
  vm.runInContext(fs.readFileSync(corePath, 'utf8'), context);
  vm.runInContext(fs.readFileSync(multiAgentPath, 'utf8'), context);
  vm.runInContext(fs.readFileSync(squadsPath, 'utf8'), context);

  const app = context.window.app;
  return { app, document, get: id => document.getElementById(id) };
}

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // 1. Verify HTML table headers
  assert.ok(html.includes('<th style="padding: 8px 12px; width: 110px; font-weight: 600; color: var(--text-muted); font-size: 11.5px;">执行耗时</th>'),
    '#ma-squad-task-table must contain "执行耗时" header');
  assert.ok(html.includes('<th style="padding: 10px 14px; width: 110px; font-weight: 600; color: var(--text-muted); font-size: 12px;">执行耗时</th>'),
    '#ma-history-table must contain "执行耗时" header');

  // 2. Behavioral verification of formatTaskDuration
  const { app, get } = createDOMFixture();

  // Test null / empty
  assert.equal(app.formatTaskDuration(null).text, '-');
  assert.equal(app.formatTaskDuration({}).text, '-');

  // Test completed job with duration_ms
  const completedJob = {
    id: 'job-1',
    status: 'done',
    duration_ms: 125000,
    created_at: '2026-10-31T01:00:00Z',
    updated_at: '2026-10-31T01:02:05Z'
  };
  const dur1 = app.formatTaskDuration(completedJob);
  assert.equal(dur1.isRunning, false);
  assert.equal(dur1.text, '2分5秒');
  assert.equal(dur1.rawText, '2分5秒');
  assert.equal(dur1.ms, 125000);

  // Test sub-second duration
  const fastJob = {
    id: 'job-fast',
    status: 'done',
    duration_ms: 400
  };
  const durFast = app.formatTaskDuration(fastJob);
  assert.equal(durFast.text, '< 1秒');

  // Test hours duration
  const longJob = {
    id: 'job-long',
    status: 'done',
    duration_ms: 5415000 // 1 hour 30 min 15 sec
  };
  const durLong = app.formatTaskDuration(longJob);
  assert.equal(durLong.text, '1小时30分');

  // Test fallback to updated_at - created_at when duration_ms is missing
  const fallbackJob = {
    id: 'job-fallback',
    status: 'done',
    created_at: '2026-10-31T01:00:00Z',
    updated_at: '2026-10-31T01:00:45Z'
  };
  const durFallback = app.formatTaskDuration(fallbackJob);
  assert.equal(durFallback.text, '45秒');
  assert.equal(durFallback.ms, 45000);

  // Test running job
  const now = Date.now();
  const runningJob = {
    id: 'job-running',
    status: 'in_progress',
    created_at: new Date(now - 30000).toISOString()
  };
  const durRunning = app.formatTaskDuration(runningJob);
  assert.equal(durRunning.isRunning, true);
  assert.ok(durRunning.text.includes('(执行中)'));
  assert.ok(durRunning.ms >= 30000);

  // 3. Test renderSquadTasksTable
  const tbodySquad = get('ma-squad-tasks');
  app.renderSquadTasksTable([]);
  assert.equal(tbodySquad.children.length, 1);
  assert.equal(tbodySquad.children[0].children[0].colSpan, 8, 'Empty row colSpan must be 8');

  // Render a list of jobs in squad task table
  app.renderSquadTasksTable([completedJob, runningJob]);
  assert.equal(tbodySquad.children.length, 2);

  const row1 = tbodySquad.children[0];
  assert.equal(row1.children.length, 8, 'Squad task row must have 8 columns');
  const durTd1 = row1.children[5]; // 6th column (0-indexed: 5)
  assert.ok(durTd1.textContent.includes('⏱️ 2分5秒'), 'Completed squad task must show formatted duration');

  const row2 = tbodySquad.children[1];
  const durTd2 = row2.children[5];
  assert.ok(durTd2.textContent.includes('(执行中)'), 'Running squad task must show live status badge');

  // 4. Test renderSquadTask (detail card)
  const detailJob = {
    id: 'job-detail-1',
    status: 'done',
    duration_ms: 65000,
    created_at: '2026-10-31T01:00:00Z',
    updated_at: '2026-10-31T01:01:05Z',
    squad: { name: '存储巡检小队' },
    symptom: '发现元数据延迟抖动',
    config: { revision: 'v2' },
    issues: [{ id: 'root', kind: 'root', status: 'done' }]
  };
  app.renderSquadTask(detailJob);
  const statusEl = get('ma-squad-task-status');
  assert.ok(statusEl.textContent.includes('⏱️ 耗时 1分5秒'), 'Detail status bar must include duration text');

  // 5. Test renderMultiAgentHistoryTable
  const tbodyHistory = get('ma-history-tbody');
  app.multiAgentAllJobsList = [completedJob, runningJob];
  app.multiAgentJobsList = [completedJob, runningJob];
  app.renderMultiAgentHistoryTable();

  assert.equal(tbodyHistory.children.length, 2);
  const histRow1 = tbodyHistory.children[0];
  assert.equal(histRow1.children.length, 10, 'Workbench history row must have 10 columns');
  const histDurTd1 = histRow1.children[7]; // 8th column (0-indexed: 7)
  assert.ok(histDurTd1.textContent.includes('⏱️ 2分5秒'), 'Workbench history row must display duration');

  // 6. Test updateMultiAgentCurrentJobBar
  app.updateMultiAgentCurrentJobBar(completedJob);
  const timeBarEl = get('ma-current-job-time');
  assert.ok(timeBarEl.textContent.includes('⏱️ 2分5秒'), 'Workbench current job bar must include duration');

  console.log('✔ All squad task duration frontend tests passed successfully!');
}

run().catch(err => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
