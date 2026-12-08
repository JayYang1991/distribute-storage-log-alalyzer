require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createHarness() {
  const nodes = new Map();
  const makeEl = (tag = 'div', id = '') => {
    const obj = {
      tag,
      id,
      children: [],
      options: [],
      value: '',
      checked: false,
      disabled: false,
      hidden: false,
      textContent: '',
      innerHTML: '',
      title: '',
      style: {},
      dataset: {},
      scrollHeight: 200,
      scrollTop: 0,
      clientHeight: 200,
      attributes: {},
      selectedOptions: [],
      classList: {
        _set: new Set(),
        add(...cls) { cls.forEach(c => this._set.add(c)); },
        remove(...cls) { cls.forEach(c => this._set.delete(c)); },
        contains(c) { return this._set.has(c); },
        toggle(c, force) {
          const next = force === undefined ? !this._set.has(c) : Boolean(force);
          if (next) this._set.add(c); else this._set.delete(c);
          return next;
        }
      },
      setAttribute(k, v) { this.attributes[k] = String(v); },
      getAttribute(k) { return this.attributes[k]; },
      append(...items) {
        for (const item of items) {
          if (item) {
            this.children.push(item);
            if (tag === 'select' && item.tag === 'option') {
              this.options.push(item);
              if (!this.value) this.value = item.value;
            }
          }
        }
      },
      replaceChildren(...items) {
        this.children = items.filter(Boolean);
        if (tag === 'select') {
          this.options = this.children.filter(c => c.tag === 'option');
          this.value = this.options[0]?.value || '';
        }
      },
      focus() {},
      scrollIntoView() {},
      querySelector() { return null; },
      querySelectorAll() { return []; }
    };
    return obj;
  };
  const getEl = id => {
    if (!nodes.has(id)) {
      const isSelect = id.endsWith('-squad') || id.endsWith('-archive') || id.endsWith('-agent') || id.startsWith('ma-squad-tasks-filter-');
      nodes.set(id, makeEl(isSelect ? 'select' : 'div', id));
    }
    return nodes.get(id);
  };

  [
    'pane-squad-tasks', 'ma-squad-tasks', 'ma-squad-task-table', 'ma-squad-tasks-empty',
    'ma-squad-tasks-badge', 'ma-squad-tasks-prev', 'ma-squad-tasks-next', 'ma-squad-tasks-page',
    'ma-squad-tasks-page-size', 'ma-squad-tasks-pagination', 'ma-squad-tasks-search',
    'ma-squad-tasks-filter-squad', 'ma-squad-tasks-filter-status', 'ma-squad-tasks-filter-mine',
    'ma-squad-task-detail', 'ma-squad-task-detail-title', 'ma-squad-task-status',
    'ma-squad-task-result-box', 'ma-squad-task-result', 'ma-squad-task-result-content',
    'ma-squad-task-result-mask', 'btn-toggle-squad-task-expand',
    'ma-squad-task-cancel', 'ma-squad-task-retry', 'ma-squad-task-escalate',
    'ma-squad-resume', 'ma-squad-detail-acceptance-card', 'ma-squad-task-stages',
    'ma-solo-chat-panel', 'ma-solo-chat-meta', 'ma-solo-chat-thread', 'ma-solo-composer',
    'ma-solo-composer-input', 'ma-solo-reset-session', 'ma-solo-stop-turn-btn', 'ma-solo-send-btn',
    'ma-wb-solo-chat-panel', 'ma-wb-solo-chat-meta', 'ma-wb-solo-chat-thread', 'ma-wb-solo-composer',
    'ma-wb-solo-composer-input', 'ma-wb-solo-reset-session', 'ma-wb-solo-stop-turn-btn', 'ma-wb-solo-send-btn',
    'btn-wb-solo-raw-inspector', 'ma-squad-list',
    'modal-diagnosis', 'ma-workbench-view-switcher', 'btn-ma-view-report', 'btn-ma-view-board', 'btn-ma-view-console',
    'ma-subtab-btn-active', 'ma-subtab-btn-history', 'ma-subpane-active', 'ma-subpane-history',
    'ma-final-diagnosis-panel', 'ma-final-diagnosis-body', 'ma-final-verdict-badge',
    'ma-history-button', 'diag-modal-title', 'diag-tab-btn-multi-agent',
    'ma-detail', 'ma-selected-issue-title', 'ma-selected-issue-badges',
    'ma-squad-drawer-triggers', 'ma-squad-unified-composer', 'btn-toggle-report-mode'
  ].forEach(id => getEl(id));

  getEl('pane-squad-tasks').style.display = 'block';

  const context = vm.createContext({
    window: { app: {} },
    document: {
      getElementById: id => getEl(id),
      createElement: tag => makeEl(tag),
      querySelector: () => null,
      querySelectorAll: () => []
    },
    console,
    localStorage: { getItem: () => '', setItem: () => {}, removeItem: () => {} },
    navigator: { clipboard: { writeText: async () => {} } },
    setTimeout: () => 1,
    clearTimeout: () => {}
  });
  const basePath = path.join(__dirname, '../../internal/web/static/js/modules');
  vm.runInContext(fs.readFileSync(path.join(basePath, 'core.js'), 'utf8'), context);
  vm.runInContext(fs.readFileSync(path.join(basePath, 'multi_agent.js'), 'utf8'), context);
  vm.runInContext(fs.readFileSync(path.join(basePath, 'squads.js'), 'utf8'), context);
  return { app: context.window.app, getEl };
}

async function run() {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  for (const id of [
    'ma-solo-chat-panel', 'ma-solo-chat-thread', 'ma-solo-composer-input',
    'ma-solo-reset-session', 'ma-solo-stop-turn-btn', 'ma-solo-send-btn',
    'ma-wb-solo-chat-panel', 'ma-wb-solo-chat-thread', 'ma-wb-solo-composer-input',
    'btn-wb-solo-raw-inspector'
  ]) {
    assert.ok(html.includes(`id="${id}"`), `index.html must contain #${id}`);
  }
  const css = fs.readFileSync(path.join(__dirname, '../../internal/web/static/css/style.css'), 'utf8');
  assert.ok(css.includes('#modal-diagnosis.ma-modal-solo-workbench .sre-workbench-subtabs-bar'), 'style.css must hide subtabs bar in solo studio');
  assert.ok(css.includes('#modal-diagnosis.ma-modal-solo-workbench #ma-wb-solo-chat-panel'), 'style.css must stretch solo chat studio full height');
  assert.ok(
    html.indexOf('id="ma-wb-solo-chat-panel"') > html.indexOf('id="ma-final-diagnosis-panel"') &&
    html.indexOf('id="ma-wb-solo-chat-panel"') < html.indexOf('id="ma-issues-panel"'),
    'workbench solo chat panel must appear between final report panel and issues panel'
  );

  const { app, getEl } = createHarness();
  app.currentUser = { username: 'alice', role: 'admin' };
  app.hasPermission = () => true;
  app.showNotification = () => {};
  app.loadSquadTasks = async () => {};
  app.renderMarkdown = text => `<div class="md">${text}</div>`;
  app.multiAgentConfig = {
    agents: [{ id: 'agent-storage', name: '存储引擎专家' }]
  };

  // 1. Legacy solo job without solo_turns synthesizes turn from issues
  const legacyTurns = app.getSoloConversationTurns({
    id: 'job-legacy',
    kind: 'solo',
    owner: 'alice',
    issues: [
      { id: 'r1', kind: 'root', status: 'done' },
      { id: 'i1', kind: 'solo_expert', question: '旧版首问', status: 'done', result: { summary: '旧版结论', report: '旧版详情' } }
    ],
    runs: [{ id: 'run-1', issue_id: 'i1', output: 'legacy trace line' }]
  });
  assert.equal(legacyTurns.length, 1);
  assert.equal(legacyTurns[0].prompt, '旧版首问');
  assert.equal(legacyTurns[0].report, '旧版详情');
  assert.equal(legacyTurns[0].run.output, 'legacy trace line');

  // 2. Multi-turn solo job rendering + trace drawer state + session reset divider + draft preservation
  const multiTurnJob = {
    id: 'job-mt-1',
    kind: 'solo',
    symptom: '延迟排查',
    direct_agent_id: 'agent-storage',
    owner: 'alice',
    solo_session_gen: 1,
    status: 'in_progress',
    issues: [
      { id: 'iss-root', kind: 'root', status: 'in_progress' },
      { id: 'iss-1', kind: 'solo_expert', status: 'done', solo_turn: 1 },
      { id: 'iss-2', kind: 'solo_expert', status: 'in_progress', solo_turn: 2, solo_session_gen: 1 }
    ],
    runs: [
      { id: 'run-1', issue_id: 'iss-1', output: 'turn 1 trace output' },
      { id: 'run-2', issue_id: 'iss-2', output: '[TRACE] turn 2 running...' }
    ],
    solo_turns: [
      {
        turn: 1,
        session_gen: 0,
        issue_id: 'iss-1',
        run_id: 'run-1',
        author: 'alice',
        prompt: '第一轮分析写延迟',
        summary: '第1轮结论',
        report: '第1轮报告正文',
        status: 'done',
        created_at: '2026-12-03T10:00:00Z'
      },
      {
        turn: 2,
        session_gen: 1,
        issue_id: 'iss-2',
        run_id: 'run-2',
        author: 'alice',
        prompt: '第二轮排查网卡',
        status: 'running',
        session_reset: true,
        created_at: '2026-12-03T10:02:00Z'
      }
    ]
  };

  getEl('ma-solo-composer-input').value = '用户正在编辑中的草稿内容';
  app.renderSquadTask(multiTurnJob);
  assert.equal(getEl('ma-solo-chat-panel').hidden, false);
  assert.equal(getEl('ma-squad-task-stages').hidden, true);
  assert.equal(getEl('ma-solo-composer-input').value, '用户正在编辑中的草稿内容', 'polling re-render must preserve unsent draft text');
  assert.equal(getEl('ma-solo-stop-turn-btn').hidden, false, 'stop turn button must show while running');
  assert.equal(getEl('ma-solo-send-btn').disabled, true, 'send button must stay disabled while turn is running');

  const threadHtml = getEl('ma-solo-chat-thread').innerHTML;
  assert.match(threadHtml, /共 2 轮对话|第 2 轮/);
  assert.match(threadHtml, /已开启全新会话上下文（第 2 代）/);
  assert.match(threadHtml, /<details class="ma-solo-trace-details" ontoggle=/, 'completed turn 1 trace must start collapsed');
  assert.match(threadHtml, /<details class="ma-solo-trace-details" open ontoggle=/, 'running turn 2 trace must start open');

  // 3. Cancel active turn triggers POST solo-cancel-turn and flips UI to idle
  const apiCalls = [];
  app.multiAgentRequest = async (reqPath, method, body) => {
    apiCalls.push({ reqPath, method, body });
    if (reqPath.endsWith('/solo-cancel-turn')) {
      return {
        ok: true,
        job: {
          ...multiTurnJob,
          status: 'done',
          issues: [
            { id: 'iss-root', kind: 'root', status: 'done' },
            { id: 'iss-1', kind: 'solo_expert', status: 'done', solo_turn: 1 },
            { id: 'iss-2', kind: 'solo_expert', status: 'cancelled', solo_turn: 2 }
          ],
          solo_turns: [
            multiTurnJob.solo_turns[0],
            { ...multiTurnJob.solo_turns[1], status: 'cancelled', error: '用户已停止当前轮次' }
          ]
        }
      };
    }
    if (reqPath.endsWith('/solo-turn')) {
      return {
        ok: true,
        job: {
          ...multiTurnJob,
          status: 'in_progress',
          solo_turns: [
            multiTurnJob.solo_turns[0],
            { ...multiTurnJob.solo_turns[1], status: 'cancelled' },
            { turn: 3, session_gen: 1, issue_id: 'iss-3', author: 'alice', prompt: body.message, status: 'queued', session_reset: body.reset_session }
          ]
        }
      };
    }
    return {};
  };

  await app.cancelSoloActiveTurn();
  assert.equal(apiCalls[0].reqPath, 'squad-tasks/job-mt-1/solo-cancel-turn');
  assert.equal(apiCalls[0].method, 'POST');
  assert.equal(getEl('ma-solo-stop-turn-btn').hidden, true);
  assert.equal(getEl('ma-solo-send-btn').disabled, false);

  // 4. Submit follow-up turn with reset_session=true
  getEl('ma-solo-composer-input').value = '请进一步给出 ethtool 命令';
  getEl('ma-solo-reset-session').checked = true;
  await app.submitSoloTurn('ma-solo');
  assert.equal(apiCalls[1].reqPath, 'squad-tasks/job-mt-1/solo-turn');
  assert.equal(apiCalls[1].method, 'POST');
  assert.equal(apiCalls[1].body.message, '请进一步给出 ethtool 命令');
  assert.equal(apiCalls[1].body.reset_session, true);
  assert.equal(getEl('ma-solo-composer-input').value, '');
  assert.equal(getEl('ma-solo-reset-session').checked, false);

  // 5. Task list row displays solo turn-count badge without disturbing squad rows
  app.renderSquadTasksTable([{ ...multiTurnJob, solo_turn_count: 3 }]);
  const row = getEl('ma-squad-tasks').children[0];
  assert.equal(row.children[2].children[1].textContent, '💬 3 轮对话');

  // 6. Orchestrated squad job hides solo chat panel
  app.renderSquadTask({
    id: 'job-sq-1',
    kind: 'squad',
    execution_mode: 'orchestrated',
    squad: { name: '标准小队' },
    issues: [{ id: 'root', kind: 'root', status: 'in_progress' }]
  });
  assert.equal(getEl('ma-solo-chat-panel').hidden, true);
  assert.equal(getEl('ma-squad-task-stages').hidden, false);

  // 7. Standalone solo workbench hides history subtab AND deliverable report view even when completed
  const completedSoloJob = {
    ...multiTurnJob,
    status: 'done',
    issues: [
      { id: 'iss-root', kind: 'root', status: 'done', result: { summary: '第1轮结论', report: '第1轮完整分析' } },
      { id: 'iss-1', kind: 'solo_expert', agent_id: 'agent-storage', status: 'done', solo_turn: 1, result: { summary: '第1轮结论', report: '第1轮完整分析' } }
    ]
  };
  app.multiAgentJob = completedSoloJob;
  app.multiAgentWorkbenchView = 'report';
  app.renderMultiAgentFinalDiagnosis(completedSoloJob);
  assert.equal(getEl('ma-final-diagnosis-panel').style.display, 'none', 'completed solo job must NOT display deliverable report panel');

  app.applyWorkbenchViewMode();
  assert.equal(app.multiAgentWorkbenchView, 'console', 'solo job must stay in conversational studio mode');
  assert.equal(getEl('modal-diagnosis').classList.contains('ma-modal-solo-workbench'), true);
  assert.equal(getEl('ma-subtab-btn-history').hidden, true, 'history subtab must be hidden for solo workbench');
  assert.equal(getEl('ma-workbench-view-switcher').hidden, true, 'view/report switcher must be hidden for solo workbench');
  assert.equal(getEl('btn-ma-view-report').hidden, true, 'report view button must be hidden for solo workbench');
  assert.equal(getEl('ma-wb-solo-chat-panel').hidden, false, 'workbench conversational studio must be visible for completed solo job');

  app.switchWorkbenchSubTab('history');
  assert.equal(app.workbenchSubTab, 'active', 'solo workbench must block switching to history subtab');

  // Switching back to orchestrated squad job restores history tab & view switcher
  app.multiAgentJob = {
    id: 'job-sq-2',
    kind: 'squad',
    execution_mode: 'orchestrated',
    status: 'in_progress',
    squad: { name: '存储小队' },
    issues: [{ id: 'root', kind: 'root', status: 'in_progress' }]
  };
  app.multiAgentWorkbenchView = 'board';
  app.applyWorkbenchViewMode();
  assert.equal(getEl('modal-diagnosis').classList.contains('ma-modal-solo-workbench'), false);
  assert.equal(getEl('ma-subtab-btn-history').hidden, false, 'history subtab must be restored for squad workbench');
  assert.equal(getEl('ma-workbench-view-switcher').hidden, false, 'view switcher must be restored for squad workbench');
  assert.equal(getEl('btn-ma-view-report').hidden, false);
  assert.equal(getEl('ma-wb-solo-chat-panel').hidden, true);

  // 8. Reconcile corrupted historical solo job where solo_turns[1].status stayed "queued" while root failed/cancelled without Run
  const corruptedSoloJob = {
    id: 'job-corrupted-1',
    kind: 'solo',
    symptom: '历史会话追问异常',
    direct_agent_id: 'agent-storage',
    owner: 'alice',
    status: 'failed',
    issues: [
      { id: 'iss-root', kind: 'root', status: 'failed', phase: 'timeout', error: '诊断任务执行超过最大总时限 (4h0m0s)，已超时终止' },
      { id: 'iss-1', kind: 'solo_expert', agent_id: 'agent-storage', status: 'done', solo_turn: 1 },
      { id: 'iss-2', kind: 'solo_expert', agent_id: 'agent-storage', status: 'cancelled', phase: 'job_timeout', solo_turn: 2 }
    ],
    runs: [
      { id: 'run-1', issue_id: 'iss-1', status: 'succeeded', output: 'turn 1 trace' }
    ],
    problems: [
      { id: 'prob-1', issue_id: 'iss-2', code: 'solo_runtime_unavailable', severity: 'warning', message: '等待执行环境就绪：宿主机客户端离线', at: '2026-12-08T06:00:00Z' }
    ],
    events: [
      { type: 'job.timeout', issue_id: 'iss-root', detail: '诊断任务执行超过最大总时限 (4h0m0s)，已超时终止', at: '2026-12-08T06:00:05Z' }
    ],
    solo_turns: [
      { turn: 1, issue_id: 'iss-1', run_id: 'run-1', author: 'alice', prompt: '首问', report: '首轮结果', status: 'done' },
      { turn: 2, issue_id: 'iss-2', author: 'alice', prompt: '历史会话追问', status: 'queued' }
    ]
  };

  const reconciledTurns = app.getSoloConversationTurns(corruptedSoloJob);
  assert.equal(reconciledTurns[1].status, 'cancelled', 'stale queued turn must reconcile to cancelled when issue cancelled');
  assert.match(reconciledTurns[1].error, /超时终止/, 'reconciled turn must inherit root timeout error');
  assert.equal(app.isSoloTurnRunning(corruptedSoloJob), false, 'reconciled job must NOT be treated as still running');

  app.renderSquadTask(corruptedSoloJob);
  assert.equal(getEl('ma-solo-send-btn').disabled, false, 'send button must NOT be stuck disabled on reconciled job');
  const corruptedHtml = getEl('ma-solo-chat-thread').innerHTML;
  assert.doesNotMatch(corruptedHtml, /正在等待宿主机执行器实时日志回传/, 'cancelled/failed turn without Run must NOT show waiting for host trace');
  assert.match(corruptedHtml, /solo_runtime_unavailable|宿主机客户端离线/, 'trace drawer must surface scheduling problems');
  assert.match(corruptedHtml, /超时终止/, 'trace drawer and card must surface failure reason');

  // 9. Live Console renders scheduling/lifecycle diagnostics when activeRun is absent (!activeRun)
  app.multiAgentJob = corruptedSoloJob;
  app.multiAgentDetailID = 'iss-2';
  app.multiAgentInspectorTab = 'terminal';
  app.renderMultiAgentDetail(true);
  const detailChildren = getEl('ma-detail').children;
  assert.ok(detailChildren.length > 0, 'terminal tab without Run must render diagnostic terminal block');
  const diagText = JSON.stringify(detailChildren[0]);
  assert.match(diagText, /平台调度与生命周期诊断/, 'no-run terminal block must show diagnostic header');
  assert.match(diagText, /宿主机客户端离线/, 'no-run terminal block must include scheduling problems');
  assert.match(diagText, /job\.timeout/, 'no-run terminal block must include lifecycle events');

  console.log('✔ Multi-turn standalone solo UI regression tests passed');
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
