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
      this.hidden = false;
      this.title = '';
      this.className = '';
      this._textContent = undefined;
      this._innerHTML = '';
      this.clicked = false;
      this.classList = {
        classes: new Set(),
        add(c) { this.classes.add(c); },
        remove(c) { this.classes.delete(c); },
        contains(c) { return this.classes.has(c); },
        toggle(c, force) {
          if (force === undefined) {
            if (this.classes.has(c)) this.classes.delete(c); else this.classes.add(c);
          } else if (force) this.classes.add(c);
          else this.classes.delete(c);
        }
      };
    }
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
      nodes.forEach(n => { if (n !== null && n !== undefined) this.children.push(n); });
    }
    replaceChildren(...nodes) {
      this._textContent = undefined;
      this.children = [];
      this.append(...nodes);
    }
    click() { this.clicked = true; }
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
    window: { app: {}, location: { origin: 'https://logs.example.com' } },
    document,
    console,
    setTimeout,
    clearTimeout,
    Date
  });

  const rootDir = path.resolve(__dirname, '../..');
  vm.runInContext(fs.readFileSync(path.join(rootDir, 'internal/web/static/js/modules/multi_agent.js'), 'utf8'), context);
  vm.runInContext(fs.readFileSync(path.join(rootDir, 'internal/web/static/js/modules/squads.js'), 'utf8'), context);
  context.window.app.formatTaskDuration = () => ({ text: '-', rawText: '-', isRunning: false, ms: 0 });

  return { app: context.window.app, get: id => getOrCreate(id), rootDir };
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

  // 1. HTML mounts and CSS semantic compliance
  for (const id of ['ma-squad-task-artifacts', 'ma-drawer-artifacts-section', 'ma-drawer-artifacts-list']) {
    assert.equal(html.split(`id="${id}"`).length - 1, 1, `id="${id}" must appear exactly once`);
  }
  for (const cls of ['.ma-artifacts-card', '.ma-artifact-item', '.ma-artifact-desc', '.ma-artifact-actions']) {
    assert.ok(css.includes(cls), `style.css must define ${cls}`);
  }
  assert.ok(!/#0b0f19|#0f172a|#131c31|#1e293b|#0b1120|rgba\(15,\s*23,\s*42/i.test(html), 'index.html must not contain hardcoded dark surface colors');

  const job = {
    id: 'job-art-1',
    kind: 'squad',
    status: 'done',
    squad: { name: 'SRE 小队' },
    issues: [{ id: 'root', kind: 'root', status: 'done' }],
    artifacts: [
      {
        id: 'art-1',
        filename: 'latency.csv',
        file_type: 'table',
        description: '各 OSD P99 延迟明细',
        size_bytes: 2048,
        status: 'finalized',
        download_url: '/api/diagnosis/jobs/job-art-1/artifacts/art-1/download',
        share_download_url: 'https://logs.example.com/api/diagnosis/jobs/job-art-1/artifacts/art-1/download?share=sh_123'
      },
      {
        id: 'art-pending',
        filename: 'pending.tmp',
        status: 'prepared',
        size_bytes: 100
      }
    ]
  };

  // 2. Detail preview renders only finalized artifact with filename, description, size, and actions
  let copied = '';
  app.copyToClipboard = async text => { copied = text; return true; };
  app.showNotification = () => {};
  app.renderSquadTask(job);
  const detailArt = get('ma-squad-task-artifacts');
  assert.equal(detailArt.hidden, false, 'detail artifacts container must be visible');
  assert.equal(findByClass(detailArt, 'ma-artifact-item').length, 1, 'only finalized artifacts must render');
  const detailText = collectText(detailArt);
  assert.ok(detailText.includes('latency.csv'), 'filename must render');
  assert.ok(detailText.includes('作用：各 OSD P99 延迟明细'), 'description must render');
  assert.ok(detailText.includes('2.0 KB'), 'formatted size must render');

  // 3. Copy link button copies share_download_url
  const buttons = findByClass(detailArt, 'ma-artifact-actions')[0].children;
  await buttons[1].onclick();
  assert.equal(copied, job.artifacts[0].share_download_url, 'copy button must copy share_download_url');

  // 4. Context drawer toggles visibility cleanly
  app.renderSquadContextDrawerMeta(job);
  assert.equal(get('ma-drawer-artifacts-section').hidden, false, 'drawer artifacts section must be visible');
  assert.equal(findByClass(get('ma-drawer-artifacts-list'), 'ma-artifact-item').length, 1);

  app.renderSquadContextDrawerMeta({ ...job, artifacts: [] });
  assert.equal(get('ma-drawer-artifacts-section').hidden, true, 'drawer artifacts section must hide when empty');

  // 5. Guest shareToken appends ?share= when share_download_url missing
  app.shareToken = 'sh_guest';
  const guestHref = app.resolveArtifactDownloadHref('job-art-1', { id: 'art-2', download_url: '/api/diagnosis/jobs/job-art-1/artifacts/art-2/download' });
  assert.equal(guestHref, '/api/diagnosis/jobs/job-art-1/artifacts/art-2/download?share=sh_guest');

  // 6. Metrics ribbon shows file count pill
  app.multiAgentWorkbenchView = 'board';
  app.renderMultiAgentMetricsRibbon(job);
  assert.ok(collectText(get('ma-metrics-ribbon')).includes('生成文件:') && collectText(get('ma-metrics-ribbon')).includes('1 个'), 'metrics ribbon must show finalized artifact count');

  // 7. Quick preview card places artifacts AFTER solo chat and squad report, uses rows="2", and renders Markdown
  const soloPanelIdx = html.indexOf('id="ma-solo-chat-panel"');
  const resultBoxIdx = html.indexOf('id="ma-squad-task-result-box"');
  const previewArtIdx = html.indexOf('id="ma-squad-task-artifacts"');
  assert.ok(soloPanelIdx > 0 && resultBoxIdx > soloPanelIdx && previewArtIdx > resultBoxIdx,
    'ma-squad-task-artifacts must sit AFTER #ma-solo-chat-panel and #ma-squad-task-result-box');
  assert.ok(/id="ma-solo-composer-input"[^>]*rows="2"/.test(html),
    'preview solo composer textarea must default to rows="2"');
  assert.ok(html.includes('<div id="ma-squad-task-result" class="ma-squad-task-result-body"></div>'),
    'ma-squad-task-result must be a div container for rendered Markdown');

  let formattedWith = '';
  app.formatMarkdown = md => { formattedWith = md; return `<h3 class="md-ok">${md}</h3>`; };
  app.renderSquadTask({
    ...job,
    issues: [{ id: 'root', kind: 'root', status: 'done', result: { report: '## 小队结论\n**已定位**' } }]
  });
  assert.equal(formattedWith, '## 小队结论\n**已定位**', 'renderSquadTask must pass report through formatMarkdown');
  assert.ok(get('ma-squad-task-result').innerHTML.includes('class="md-ok"'), 'rendered Markdown HTML must be mounted in #ma-squad-task-result');

  console.log('✔ test_task_artifacts_ui.js passed');
}

run().catch(err => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
