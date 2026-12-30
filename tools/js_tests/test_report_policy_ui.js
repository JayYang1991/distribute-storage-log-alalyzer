require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createFixture() {
  const els = new Map();
  function makeEl(id) {
    return {
      id,
      value: '',
      textContent: '',
      className: '',
      style: {},
      dataset: {},
      hidden: false,
      children: [],
      classList: {
        add() {},
        remove() {},
        toggle() {},
        contains() { return false; }
      },
      append() {},
      replaceChildren() {},
      querySelector() { return null; },
      querySelectorAll() { return []; }
    };
  }
  const get = id => {
    if (!els.has(id)) els.set(id, makeEl(id));
    return els.get(id);
  };
  const document = {
    activeElement: null,
    getElementById: get,
    createElement: tag => makeEl(tag),
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener() {}
  };
  const context = vm.createContext({
    window: { app: {}, location: { origin: 'http://localhost' } },
    document,
    console,
    setTimeout: () => 0,
    clearTimeout: () => {},
    Date
  });
  const rootDir = path.resolve(__dirname, '../..');
  vm.runInContext(fs.readFileSync(path.join(rootDir, 'internal/web/static/js/modules/multi_agent.js'), 'utf8'), context);
  vm.runInContext(fs.readFileSync(path.join(rootDir, 'internal/web/static/js/modules/squads.js'), 'utf8'), context);
  return { app: context.window.app, get, rootDir };
}

function run() {
  const { app, get, rootDir } = createFixture();
  const html = fs.readFileSync(path.join(rootDir, 'internal/web/static/index.html'), 'utf8');

  // 1. HTML uniqueness checks for global policy card & agent/squad overrides.
  for (const id of [
    'ma-report-policy-card',
    'ma-report-policy-preset',
    'btn-apply-report-preset',
    'btn-reset-report-policy',
    'btn-preview-report-policy',
    'ma-rp-style',
    'ma-rp-summary-guidance',
    'ma-rp-summary-max-chars',
    'ma-rp-solo-override',
    'ma-rp-solo-template',
    'ma-rp-squad-leader-style',
    'ma-rp-squad-leader-template',
    'ma-rp-squad-member-template',
    'ma-report-policy-warn',
    'ma-report-policy-preview',
    'ma-report-policy-preview-body',
    'ma-squad-report-template',
    'ma-agent-report-template'
  ]) {
    assert.equal(html.split(`id="${id}"`).length - 1, 1, `index.html must contain unique id="${id}"`);
  }

  // 2. Tabs switch visibility cleanly.
  app.switchReportPolicyTab('solo');
  assert.equal(get('ma-rp-pane-solo').style.display, 'flex');
  assert.equal(get('ma-rp-pane-general').style.display, 'none');
  assert.equal(get('ma-rp-pane-squad').style.display, 'none');

  // 3. Preset populates style, summary guidance, and templates and captures into multiAgentConfig.
  app.multiAgentConfig = { agents: [], squads: [], bindings: [], skills: [] };
  app.applyReportPolicyPreset('rca_full');
  assert.ok(get('ma-rp-style').value.includes('严谨客观'));
  assert.ok(get('ma-rp-solo-template').value.includes('故障时间线'));
  assert.ok(get('ma-rp-squad-leader-template').value.includes('替代解释与排除依据'));
  assert.ok(app.multiAgentConfig.report_policy && app.multiAgentConfig.report_policy.solo_report_template.includes('故障时间线'));

  // 4. Protocol warning triggers when squad template references workflow_action or acceptance_checks.
  get('ma-rp-squad-leader-template').value = '{"workflow_action":"complete"}';
  app.checkReportPolicyWarnings();
  assert.equal(get('ma-report-policy-warn').style.display, 'block');
  assert.ok(get('ma-report-policy-warn').textContent.includes('workflow_action'));

  // 5. Preview renders assembled prompt for active tab.
  app.switchReportPolicyTab('squad');
  app.toggleReportPolicyPreview(true);
  assert.equal(get('ma-report-policy-preview').style.display, 'block');
  assert.ok(get('ma-report-policy-preview-body').textContent.includes('系统锁定'));
  assert.ok(get('ma-report-policy-preview-body').textContent.includes('队长最终报告模板'));

  // 6. Reset clears all overrides and removes report_policy from config.
  app.resetReportPolicyDefaults();
  assert.equal(get('ma-rp-style').value, '');
  assert.equal(get('ma-rp-summary-max-chars').value, '0');
  assert.equal(app.multiAgentConfig.report_policy, undefined);
  assert.equal(get('ma-report-policy-warn').style.display, 'none');

  console.log('✔ test_report_policy_ui.js passed');
}

run();
