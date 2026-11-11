require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.resolve(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // 1. 验证 HTML 结构中关键元素存在
  assert.ok(html.includes('id="ma-squad-task-time-badge"'), 'index.html 必须包含 ma-squad-task-time-badge 徽章');
  assert.ok(html.includes('id="ma-squad-task-time-badge-text"'), 'index.html 必须包含 ma-squad-task-time-badge-text 文本容器');
  assert.ok(html.includes('id="ma-squad-task-time-adjust-btn"'), 'index.html 必须包含 ma-squad-task-time-adjust-btn 微调按钮');
  assert.ok(html.includes('<details id="ma-squad-task-time-advanced"'), 'index.html 必须包含折叠面板 ma-squad-task-time-advanced');

  // 2. 模拟前端 DOM 环境测试 squads.js 交互
  const elements = new Map();
  const getEl = (id) => {
    if (!elements.has(id)) {
      elements.set(id, {
        id,
        value: '',
        textContent: '',
        style: {},
        open: false,
        focus() {}
      });
    }
    return elements.get(id);
  };

  const windowMock = {
    app: {},
    location: { origin: 'http://localhost' },
    document: {
      getElementById: (id) => getEl(id)
    }
  };

  const sandbox = {
    window: windowMock,
    document: windowMock.document,
    el: (id) => getEl(id),
    setTimeout: (fn) => fn(),
    clearTimeout: () => {},
    Date: Date,
    console: console
  };
  vm.createContext(sandbox);

  const squadsJs = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/squads.js'), 'utf8');
  vm.runInContext(squadsJs, sandbox);
  const app = sandbox.window.app;

  assert.equal(typeof app.onSquadTaskInput, 'function', 'app 必须导出 onSquadTaskInput');
  assert.equal(typeof app.adjustSquadTaskTimeWindow, 'function', 'app 必须导出 adjustSquadTaskTimeWindow');
  assert.equal(typeof app.onSquadTaskTimeManualInput, 'function', 'app 必须导出 onSquadTaskTimeManualInput');

  // 测试用例 A: 默认状态（无输入）
  getEl('ma-squad-task-title').value = '';
  getEl('ma-squad-task-description').value = '';
  getEl('ma-squad-task-window-start').value = '';
  getEl('ma-squad-task-window-end').value = '';
  app.onSquadTaskInput();
  assert.ok(getEl('ma-squad-task-time-badge-text').textContent.includes('未显式指定时'), '默认提示应为智能推导或队长规划');
  assert.equal(getEl('ma-squad-task-time-adjust-btn').style.display, 'none', '无时间线索时微调按钮应隐藏');

  // 测试用例 B: 输入标准时间段
  getEl('ma-squad-task-title').value = '排查 2026-11-10 14:10:00 至 2026-11-10 15:30:00 期间的慢请求';
  app.onSquadTaskInput();
  assert.ok(getEl('ma-squad-task-time-badge-text').textContent.includes('2026-11-10 14:10:00 ~ 2026-11-10 15:30:00'), '应自动识别标准时间并更新 badge');
  assert.equal(getEl('ma-squad-task-time-adjust-btn').style.display, 'inline-block', '识别出标准时间后微调按钮应显示');

  // 测试用例 C: 点击微调，自动展开折叠面板并填充时间
  app.adjustSquadTaskTimeWindow();
  assert.equal(getEl('ma-squad-task-time-advanced').open, true, '微调应自动展开折叠面板');
  assert.equal(getEl('ma-squad-task-window-start').value, '2026-11-10 14:10:00', '起始时间应被正确回填');
  assert.equal(getEl('ma-squad-task-window-end').value, '2026-11-10 15:30:00', '截止时间应被正确回填');
  assert.ok(getEl('ma-squad-task-time-badge-text').textContent.includes('已设定手动时间窗口'), '手动填充后 badge 应切换为最高优先级提示');

  // 测试用例 D: 输入中文自然语言时间（如“下午两点半”）
  getEl('ma-squad-task-window-start').value = '';
  getEl('ma-squad-task-window-end').value = '';
  getEl('ma-squad-task-title').value = '分析存储节点异常';
  getEl('ma-squad-task-description').value = '今天下午两点半左右 OSD 发生抖动';
  app.onSquadTaskInput();
  assert.ok(getEl('ma-squad-task-time-badge-text').textContent.includes('识别到自然语言时间线索'), '应识别出中文口语时间线索');

  console.log('✔ 全部时间窗口 UI 交互演进与微调看护用例通过！');
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
