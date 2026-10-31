require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // 1. Verify HTML Structure
  assert.ok(html.includes('id="modal-diagnosis-share"'), 'modal-diagnosis-share must exist');
  assert.ok(html.includes('id="diag-share-target-desc"'), 'diag-share-target-desc must exist');
  assert.ok(html.includes('id="diag-share-url-input"'), 'diag-share-url-input must exist');
  assert.ok(html.includes('id="btn-diag-share-copy-url"'), 'btn-diag-share-copy-url must exist');
  assert.ok(html.includes('id="diag-share-summary-text"'), 'diag-share-summary-text must exist');
  assert.ok(html.includes('id="btn-diag-share-copy-summary"'), 'btn-diag-share-copy-summary must exist');
  assert.ok(html.includes('id="btn-share-final-diagnosis"'), 'btn-share-final-diagnosis must exist in delivery report panel');
  assert.ok(html.includes('id="btn-share-workbench-job"'), 'btn-share-workbench-job must exist in workbench toolbar');

  assert.ok(html.includes("app.shareCurrentMultiAgentJob()"), 'buttons must call app.shareCurrentMultiAgentJob()');
  assert.ok(html.includes("app.copyDiagnosisShareUrl()"), 'modal must call app.copyDiagnosisShareUrl()');
  assert.ok(html.includes("app.copyDiagnosisShareSummary()"), 'modal must call app.copyDiagnosisShareSummary()');

  // 2. Behavioral verification in JS VM
  const domElements = new Map();
  function getOrCreateElement(id) {
    if (!domElements.has(id)) {
      domElements.set(id, {
        id,
        value: '',
        innerText: '',
        innerHTML: '',
        textContent: '',
        className: '',
        style: {},
        classList: {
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
          },
          classes: new Set()
        },
        select() {},
        focus() {},
        append() {},
        replaceChildren() {},
        children: []
      });
    }
    return domElements.get(id);
  }

  let clipboardContent = '';
  let openedModal = null;
  let notifications = [];

  const app = {
    multiAgentJob: null,
    currentFinalDiagnosisIssueID: null,
    currentDiagnosisArchiveID: null,
    currentArchiveId: null,
    shareToken: null,
    shareInfo: null,
    token: null,

    escape(str) {
      return String(str || '').replace(/[&<>"']/g, s => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[s]));
    },
    showNotification(msg, type) {
      notifications.push({ msg, type });
    },
    openModal(id) {
      openedModal = id;
    },
    closeModal(id) {
      if (openedModal === id) openedModal = null;
    },
    async copyToClipboard(text) {
      clipboardContent = text;
      return true;
    },
    async api(url, method, body) {
      if (url === '/api/shares' && method === 'POST') {
        return {
          ok: true,
          json: async () => ({
            share_id: 'sh_mock_777',
            archive_id: body.archive_id,
            job_id: body.job_id,
            archive_name: 'test-cluster-logs.tar.gz'
          })
        };
      }
      return { ok: false, status: 404, text: async () => 'Not found' };
    }
  };

  const sandbox = {
    app,
    window: {
      app,
      location: {
        origin: 'http://127.0.0.1:8080',
        pathname: '/'
      }
    },
    document: {
      getElementById: (id) => getOrCreateElement(id),
      querySelector: () => null,
      querySelectorAll: () => []
    },
    navigator: {
      clipboard: {
        writeText: async (t) => { clipboardContent = t; }
      }
    },
    URLSearchParams: globalThis.URLSearchParams,
    setTimeout: (fn) => fn(),
    console
  };

  vm.createContext(sandbox);

  // Load multi_agent.js module into sandbox
  const multiAgentJsPath = path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js');
  const multiAgentCode = fs.readFileSync(multiAgentJsPath, 'utf8');
  vm.runInContext(multiAgentCode, sandbox);

  // Test Case A: No job selected warning
  app.multiAgentJob = null;
  notifications = [];
  await app.shareCurrentMultiAgentJob();
  assert.equal(notifications.length, 1);
  assert.ok(notifications[0].msg.includes('未选择任何诊断任务'), 'must warn when no job is selected');

  // Test Case B: Successful share generation with structured markdown summary
  app.multiAgentJob = {
    id: 'job_share_test_001',
    archive_id: 'arc_share_test_001',
    title: '分布式元数据服务心跳断连',
    status: 'completed',
    issues: [
      {
        id: 'iss_synth',
        kind: 'synthesis',
        status: 'completed',
        component: 'mds/coordinator',
        result: {
          verdict: 'root_cause_found',
          root_cause: 'TCP 端口耗尽导致元数据心跳保活失败',
          summary: '网络套接字泄漏导致保活失败',
          report: '### 交付报告\n\n已定位到网络连接池未释放。'
        }
      }
    ]
  };
  app.currentFinalDiagnosisIssueID = 'iss_synth';

  notifications = [];
  openedModal = null;
  await app.shareCurrentMultiAgentJob();

  assert.equal(openedModal, 'modal-diagnosis-share', 'must open modal-diagnosis-share');
  assert.ok(notifications.some(n => n.msg.includes('直达分享链接已生成')), 'must show success notification');

  const expectedUrl = 'http://127.0.0.1:8080/?archive_id=arc_share_test_001&job_id=job_share_test_001&share=sh_mock_777';
  assert.equal(clipboardContent, expectedUrl, 'clipboard must receive share deep link');

  const inputEl = getOrCreateElement('diag-share-url-input');
  assert.equal(inputEl.value, expectedUrl, 'input must display share deep link');

  const summaryEl = getOrCreateElement('diag-share-summary-text');
  assert.ok(summaryEl.value.includes('【AI 协同诊断结果简报】'), 'summary must include header');
  assert.ok(summaryEl.value.includes('分布式元数据服务心跳断连'), 'summary must include task title');
  assert.ok(summaryEl.value.includes('test-cluster-logs.tar.gz'), 'summary must include archive filename');
  assert.ok(summaryEl.value.includes('根因已锁定'), 'summary must include verdict');
  assert.ok(summaryEl.value.includes('TCP 端口耗尽导致元数据心跳保活失败'), 'summary must include root cause');
  assert.ok(summaryEl.value.includes(expectedUrl), 'summary must include direct link');

  const descEl = getOrCreateElement('diag-share-target-desc');
  assert.ok(descEl.innerHTML.includes('分布式元数据服务心跳断连'), 'desc card must include task title');
  assert.ok(descEl.innerHTML.includes('根因已锁定'), 'desc card must display root cause locked badge');

  // Test Case C: Copy URL button action
  clipboardContent = '';
  notifications = [];
  await app.copyDiagnosisShareUrl();
  assert.equal(clipboardContent, expectedUrl, 'copyDiagnosisShareUrl must write url to clipboard');
  assert.ok(notifications.some(n => n.msg.includes('已复制到剪贴板')), 'must notify on url copy');

  // Test Case D: Copy Summary button action
  clipboardContent = '';
  notifications = [];
  await app.copyDiagnosisShareSummary();
  assert.equal(clipboardContent, summaryEl.value, 'copyDiagnosisShareSummary must write summary text to clipboard');
  assert.ok(notifications.some(n => n.msg.includes('结构化诊断简报已复制')), 'must notify on summary copy');

  // Test Case E: Verify startup deep link handling in core.js
  const coreJsPath = path.join(__dirname, '../../internal/web/static/js/modules/core.js');
  const coreCode = fs.readFileSync(coreJsPath, 'utf8');
  assert.ok(coreCode.includes('jobParam = urlParams.get("job_id")'), 'core.js must parse job_id param');
  assert.ok(coreCode.includes('this.openJobInWorkbench(targetJob)'), 'core.js must call openJobInWorkbench on startup');
  assert.ok(coreCode.includes('this.pendingShareTarget = { archiveID: archiveParam, file: fileParam, jobID: jobParam }'), 'core.js must record pendingShareTarget with jobID');

  console.log('✔ Agent 协同工作台诊断结果一键分享前后端交互与深度链接看护测试 100% 通过！');
}

run().catch(err => {
  console.error('❌ 测试运行异常:', err);
  process.exit(1);
});
