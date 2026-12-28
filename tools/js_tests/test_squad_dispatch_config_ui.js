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
      this.selected = false;
      this.hidden = false;
      this.open = false;
      this.disabled = false;
      this.type = '';
      this.min = '';
      this.max = '';
      this.rows = 2;
      this.placeholder = '';
      this.className = '';
      this._textContent = undefined;
      this.classList = {
        classes: new Set(),
        add(c) { this.classes.add(c); },
        remove(c) { this.classes.delete(c); },
        contains(c) { return this.classes.has(c); }
      };
    }
    get options() { return this.children.filter(c => c.tag === 'option'); }
    get selectedOptions() { return this.options.filter(c => c.selected); }
    get textContent() {
      if (this._textContent !== undefined) return this._textContent;
      return this.children.map(c => typeof c === 'string' ? c : (c.textContent || '')).join('');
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
        if (node.tag === selector) out.push(node);
        (node.children || []).forEach(walk);
      };
      this.children.forEach(walk);
      return out;
    }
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

  const document = {
    getElementById: id => get(id),
    createElement: tag => new Element(tag)
  };

  const context = vm.createContext({
    window: { app: {} },
    document,
    console,
    setTimeout: () => 0,
    clearTimeout: () => {},
    Date
  });

  const rootDir = path.resolve(__dirname, '../..');
  vm.runInContext(fs.readFileSync(path.join(rootDir, 'internal/web/static/js/modules/multi_agent.js'), 'utf8'), context);
  vm.runInContext(fs.readFileSync(path.join(rootDir, 'internal/web/static/js/modules/squads.js'), 'utf8'), context);
  const html = fs.readFileSync(path.join(rootDir, 'internal/web/static/index.html'), 'utf8');
  return { app: context.window.app, get, html };
}

async function run() {
  const { app, get, html } = createFixture();

  // 1. HTML includes new collapsible editor sections and task override controls.
  for (const id of [
    'ma-squad-member-profiles-list',
    'ma-squad-dispatch-mode',
    'ma-squad-routing-strategy',
    'ma-squad-max-rounds',
    'ma-squad-max-assignments-per-round',
    'ma-squad-max-total-stages',
    'ma-squad-allow-dynamic-invite',
    'ma-squad-require-independent-review',
    'ma-squad-default-criteria-list',
    'ma-squad-routing-rules-list',
    'ma-squad-blueprints-list',
    'ma-squad-preview-result',
    'ma-squad-task-dispatch-mode',
    'ma-squad-task-stage-preset',
    'ma-squad-task-require-agents',
    'ma-squad-task-exclude-agents',
    'ma-squad-task-target-components'
  ]) {
    assert.ok(html.includes(`id="${id}"`), `index.html missing #${id}`);
  }

  const initialSquad = {
    id: 'sq-1',
    name: 'Storage Squad',
    description: 'desc',
    workflow_type: 'diagnostic',
    leader_agent_id: 'leader',
    member_ids: ['leader', 'osd', 'rev'],
    max_concurrent_members: 64,
    max_concurrent_jobs: 80,
    member_profiles: [
      { agent_id: 'osd', role: '主排查', capabilities: ['bluestore', 'io'], dispatch_mode: 'required', priority: 90, fallback_agent_id: 'rev', max_tasks_per_job: 3 }
    ],
    dispatch_policy: {
      mode: 'blueprint_seed',
      routing_strategy: 'rules_first',
      max_rounds: 12,
      max_assignments_per_round: 8,
      max_total_stages: 64,
      allow_dynamic_invite: false,
      require_independent_review: true,
      default_criteria: [{ id: 'C1', description: '定位根因', verification: '检查报告' }]
    },
    routing_rules: [
      { id: 'r1', name: 'IO Rule', enabled: true, priority: 30, keywords: ['io'], target_agent_ids: ['osd'], stage_preset_id: 'io-flow', enforce: true }
    ],
    stage_blueprints: [
      { id: 's1', group: 'io-flow', title: '排查', agent_id: 'osd', instructions: '分析 {{title}}' },
      { id: 's2', group: 'io-flow', title: '复核', agent_id: 'rev', instructions: '复核', depends_on: ['s1'] }
    ]
  };

  app.currentUser = { username: 'admin', role: 'admin' };
  app.openModal = () => {};
  app.closeModal = () => {};
  app.multiAgentConfig = {
    agents: [
      { id: 'leader', name: '队长' },
      { id: 'osd', name: 'OSD 专家' },
      { id: 'rev', name: '复核专家' }
    ],
    squads: [initialSquad],
    skills: []
  };

  // 2. renderAgentSquads displays role labels and compact policy badges.
  app.renderAgentSquads();
  const listText = get('ma-squad-list').textContent;
  assert.match(listText, /\[主排查\] OSD 专家/);
  assert.match(listText, /蓝图起跑 \(2阶段\)/);
  assert.match(listText, /1条路由/);
  assert.match(listText, /独立复核/);
  assert.match(listText, /1条固定标准/);

  // 3. Round-trip editAgentSquad -> saveAgentSquad preserves all fields and 128 concurrency limits.
  let savedConfig = null;
  app.publishMultiAgentConfig = async () => {
    savedConfig = JSON.parse(JSON.stringify(app.multiAgentConfig));
    app.multiAgentConfigDirty = false;
  };
  await app.editAgentSquad('sq-1');
  get('ma-squad-max-concurrent-members').value = '96';
  get('ma-squad-max-concurrent-jobs').value = '128';
  await app.saveAgentSquad();
  const saved = savedConfig.squads[0];
  assert.equal(saved.max_concurrent_members, 96);
  assert.equal(saved.max_concurrent_jobs, 128);
  assert.equal(saved.member_profiles[0].fallback_agent_id, 'rev');
  assert.equal(saved.dispatch_policy.mode, 'blueprint_seed');
  assert.equal(saved.dispatch_policy.allow_dynamic_invite, false);
  assert.equal(saved.dispatch_policy.require_independent_review, true);
  assert.equal(saved.dispatch_policy.default_criteria.length, 1);
  assert.equal(saved.routing_rules[0].id, 'r1');
  assert.equal(saved.stage_blueprints.length, 2);

  // 4. previewSquadDispatch calls preview endpoint and renders matched rules & stages.
  await app.editAgentSquad('sq-1');
  get('ma-squad-preview-title').value = 'OSD IO 抖动';
  get('ma-squad-preview-tags').value = 'ceph, prod';
  let previewCall = null;
  app.multiAgentRequest = async (url, method, body) => {
    previewCall = { url, method, body };
    return {
      ok: true,
      valid: true,
      decision: {
        effective_mode: 'blueprint_seed',
        routing_strategy: 'rules_first',
        matched_rules: [{ rule_id: 'r1', name: 'IO Rule', matched_reasons: ['keyword:io'] }],
        required_agents: ['osd'],
        seeded_stages: [{ id: 's1', agent_id: 'osd' }, { id: 's2', agent_id: 'rev', depends_on: ['s1'] }]
      }
    };
  };
  await app.previewSquadDispatch();
  assert.equal(previewCall.url, 'squads/sq-1/preview-dispatch');
  assert.deepEqual(Array.from(previewCall.body.archive_tags), ['ceph', 'prod']);
  assert.match(get('ma-squad-preview-result').textContent, /IO Rule/);
  assert.match(get('ma-squad-preview-result').textContent, /s1\(osd\) → s2\(rev<-s1\)/);

  // 5. onSquadTaskSquadChange populates preset groups and createSquadTask sends overrides.
  get('ma-squad-task-squad').value = 'sq-1';
  app.onSquadTaskSquadChange();
  const presetOpts = get('ma-squad-task-stage-preset').options.map(o => o.value);
  assert.ok(presetOpts.includes('io-flow'), 'expected io-flow preset option');
  get('ma-cb-req-agent-osd').checked = true;
  get('ma-cb-ex-agent-rev').checked = true;
  get('ma-squad-task-dispatch-mode').value = 'blueprint_strict';
  get('ma-squad-task-stage-preset').value = 'io-flow';
  get('ma-squad-task-target-components').value = 'osd, mon';
  get('ma-squad-task-archive').value = 'arc-1';
  get('ma-squad-task-title').value = 'Run IO check';
  get('ma-squad-task-description').value = 'Check slow ops';

  let postedTask = null;
  app.multiAgentRequest = async (url, method, body) => {
    postedTask = { url, method, body };
    return { id: 'task-1' };
  };
  app.loadSquadTasks = async () => {};
  app.openSquadWorkbench = async () => {};
  await app.createSquadTask();
  assert.equal(postedTask.url, 'squad-tasks');
  assert.equal(postedTask.body.dispatch_mode, 'blueprint_strict');
  assert.equal(postedTask.body.stage_preset_id, 'io-flow');
  assert.deepEqual(Array.from(postedTask.body.require_agents), ['osd']);
  assert.deepEqual(Array.from(postedTask.body.exclude_agents), ['rev']);
  assert.deepEqual(Array.from(postedTask.body.target_components), ['osd', 'mon']);

  console.log('PASS: squad dispatch config, preview, badges, and task override UI verified');
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
