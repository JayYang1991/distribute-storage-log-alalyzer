require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // ========================================================
  // 1. 静态 HTML 模态框结构与属性看护
  // ========================================================
  console.log('[Test 1] 验证全局非阻塞模态框静态 DOM 结构完整性...');
  assert.ok(html.includes('id="modal-generic-confirm"'), 'modal-generic-confirm must exist');
  assert.ok(html.includes('id="btn-generic-confirm-ok"'), 'btn-generic-confirm-ok must exist');
  assert.ok(html.includes('id="btn-generic-confirm-cancel"'), 'btn-generic-confirm-cancel must exist');

  assert.ok(html.includes('id="modal-generic-prompt"'), 'modal-generic-prompt must exist');
  assert.ok(html.includes('id="modal-generic-prompt-input"'), 'modal-generic-prompt-input must exist');
  assert.ok(html.includes('id="btn-generic-prompt-toggle-pwd"'), 'btn-generic-prompt-toggle-pwd must exist');
  assert.ok(html.includes('id="btn-generic-prompt-ok"'), 'btn-generic-prompt-ok must exist');

  assert.ok(html.includes('id="modal-generic-code-view"'), 'modal-generic-code-view must exist');
  assert.ok(html.includes('id="modal-generic-code-content"'), 'modal-generic-code-content must exist');
  assert.ok(html.includes('id="modal-generic-code-meta"'), 'modal-generic-code-meta must exist');
  assert.ok(html.includes('id="btn-generic-code-copy"'), 'btn-generic-code-copy must exist');

  assert.ok(html.includes('id="modal-manual-verification"'), 'modal-manual-verification must exist');
  assert.ok(html.includes('id="manual-verify-summary-card"'), 'manual-verify-summary-card must exist');
  assert.ok(html.includes('id="manual-verify-reason"'), 'manual-verify-reason must exist');
  assert.ok(html.includes('id="manual-verify-result-ref"'), 'manual-verify-result-ref must exist');
  assert.ok(html.includes('id="manual-verify-observed"'), 'manual-verify-observed must exist');
  assert.ok(html.includes('id="btn-manual-verify-submit"'), 'btn-manual-verify-submit must exist');
  console.log('✔ 测试用例 1 通过！静态模态框全要素就绪。');

  // ========================================================
  // 2. JS 行为与 Promise 对话框契约看护 (Node.js 模拟 DOM)
  // ========================================================
  console.log('[Test 2] 验证 core.js 核心非阻塞模态框方法交互契约...');

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.attributes = {};
      this._textContent = '';
      this._innerHTML = '';
      this.value = '';
      this.type = 'text';
      this.placeholder = '';
      this.classes = new Set();
    }
    get textContent() { return this._textContent; }
    set textContent(v) { this._textContent = String(v ?? ''); }
    get innerHTML() { return this._innerHTML; }
    set innerHTML(v) { this._innerHTML = String(v ?? ''); }
    get classList() {
      return {
        add: (...names) => names.forEach(n => this.classes.add(n)),
        remove: (...names) => names.forEach(n => this.classes.delete(n)),
        contains: (name) => this.classes.has(name)
      };
    }
    focus() {}
    select() {}
    querySelector() { return null; }
    querySelectorAll() { return []; }
  }

  const domElements = new Map();
  function getOrCreate(id) {
    if (!domElements.has(id)) {
      domElements.set(id, new Element());
    }
    return domElements.get(id);
  }

  const toasts = [];
  const copiedTexts = [];

  const context = {
    window: {},
    document: {
      body: new Element('body'),
      getElementById: (id) => getOrCreate(id),
      createElement: (tag) => new Element(tag),
      querySelector: () => null,
      querySelectorAll: () => []
    },
    console: {
      log: console.log,
      warn: () => {},
      error: () => {}
    },
    setTimeout: (fn) => fn(),
    clearTimeout: () => {},
    localStorage: { getItem: () => null, setItem: () => {} }
  };
  context.window = context;

  const coreCode = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/core.js'), 'utf8');
  vm.createContext(context);
  vm.runInContext(coreCode, context);
  const app = context.window.app;

  // Mock Toast 与 Copy
  app.toast = (msg, type) => {
    toasts.push({ msg, type });
  };
  app.copyToClipboard = async (text) => {
    copiedTexts.push(text);
    return true;
  };

  // --- 2.1 confirmModal & alertModal ---
  {
    // 测试 confirmModal 确认
    const p1 = app.confirmModal({ title: "测试删除", message: "确定删除吗？", type: "danger" });
    const modalEl = getOrCreate("modal-generic-confirm");
    assert.ok(modalEl.classList.contains("active"), "confirm modal must be open");
    assert.equal(getOrCreate("modal-generic-confirm-title-text").textContent, "测试删除");
    assert.equal(getOrCreate("btn-generic-confirm-cancel").style.display, "", "cancel btn should be visible");
    app._resolveGenericConfirm(true);
    const r1 = await p1;
    assert.equal(r1, true, "confirmModal must resolve true on ok");
    assert.ok(!modalEl.classList.contains("active"), "confirm modal must be closed");

    // 测试 alertModal (单按钮模式)
    const p2 = app.alertModal({ title: "成功提示", message: "操作已完成" });
    assert.equal(getOrCreate("btn-generic-confirm-cancel").style.display, "none", "cancel btn must be hidden in singleButton mode");
    assert.equal(getOrCreate("btn-generic-confirm-ok").textContent, "我知道了");
    app._resolveGenericConfirm(true);
    const r2 = await p2;
    assert.equal(r2, true, "alertModal must resolve true");
  }
  console.log('✔ 测试用例 2.1 通过！confirmModal 与 alertModal 契约符合预期。');

  // --- 2.2 promptModal ---
  {
    const promptPromise = app.promptModal({
      title: "解密备份包",
      message: "请输入解密密码:",
      isPassword: true
    });
    const promptModalEl = getOrCreate("modal-generic-prompt");
    assert.ok(promptModalEl.classList.contains("active"), "prompt modal must be open");
    const input = getOrCreate("modal-generic-prompt-input");
    assert.equal(input.type, "password", "password mode must set input type to password");
    assert.equal(getOrCreate("btn-generic-prompt-toggle-pwd").style.display, "block");

    // 密码明文切换
    app._togglePromptPasswordVisibility();
    assert.equal(input.type, "text", "toggled password must be text");
    app._togglePromptPasswordVisibility();
    assert.equal(input.type, "password", "toggled password must revert to password");

    // 提交数据
    input.value = "SecretPassword123";
    app._submitGenericPrompt({ preventDefault: () => {} });
    const promptVal = await promptPromise;
    assert.equal(promptVal, "SecretPassword123", "promptModal must resolve inputted string");
    assert.ok(!promptModalEl.classList.contains("active"), "prompt modal must be closed");

    // 测试取消输入
    const cancelPromise = app.promptModal({ title: "取消测试" });
    app._resolveGenericPrompt(null);
    const cancelVal = await cancelPromise;
    assert.equal(cancelVal, null, "promptModal must resolve null on cancel");
  }
  console.log('✔ 测试用例 2.2 通过！promptModal 口令掩码与值提交符合预期。');

  // --- 2.3 showCodeModal ---
  {
    const longPrompt = "System Prompt Line 1\nLine 2: Token analysis\nLine 3: 诊断证据链与工具回执";
    app.showCodeModal({
      title: "大模型系统提示词",
      desc: "请查看提示词全文",
      content: longPrompt
    });
    const codeModalEl = getOrCreate("modal-generic-code-view");
    assert.ok(codeModalEl.classList.contains("active"), "code view modal must be open");
    assert.equal(getOrCreate("modal-generic-code-title").textContent, "大模型系统提示词");
    assert.equal(getOrCreate("modal-generic-code-content").value, longPrompt);
    assert.ok(getOrCreate("modal-generic-code-meta").textContent.includes("3 行"), "meta must report line count");

    // 触发复制
    await app._copyGenericCodeContent();
    assert.equal(copiedTexts[copiedTexts.length - 1], longPrompt, "copied content must match exact raw prompt with newlines");
    assert.ok(toasts.some(t => t.msg.includes("已成功复制全文")), "toast should confirm copy");
    app.closeModal("modal-generic-code-view");
  }
  console.log('✔ 测试用例 2.3 通过！showCodeModal 大文本高保真查看与复制符合预期。');

  // --- 2.4 showManualVerificationModal ---
  {
    const mockOp = {
      key: "op_disk_offline",
      tool: "ceph_osd_safe_to_destroy",
      stage_id: "stage-storage-repair",
      result_ref: "ref-disk-001",
      error: "Command timed out after 30000ms"
    };

    const verifyPromise = app.showManualVerificationModal({
      op: mockOp,
      outcome: "completed"
    });

    const verifyModalEl = getOrCreate("modal-manual-verification");
    assert.ok(verifyModalEl.classList.contains("active"), "manual verification modal must be open");
    assert.ok(getOrCreate("manual-verify-summary-card").innerHTML.includes("ceph_osd_safe_to_destroy"));
    assert.ok(getOrCreate("manual-verify-summary-card").innerHTML.includes("Command timed out"));

    // 必填项校验：未填写 reason 时阻断并 Toast 告警
    toasts.length = 0;
    app._submitManualVerification({ preventDefault: () => {} });
    assert.ok(toasts.some(t => t.msg.includes("请填写实际核验方法和依据")), "empty reason must trigger warning toast");

    // 填写 reason 与 ref 后提交
    getOrCreate("manual-verify-reason").value = "宿主机上执行 ceph osd tree 确认 OSD 已标记为 down/out";
    getOrCreate("manual-verify-result-ref").value = "ref-disk-001";
    app._submitManualVerification({ preventDefault: () => {} });

    const payload = await verifyPromise;
    assert.equal(payload.outcome, "completed");
    assert.equal(payload.reason, "宿主机上执行 ceph osd tree 确认 OSD 已标记为 down/out");
    assert.equal(payload.result_ref, "ref-disk-001");
    assert.ok(!verifyModalEl.classList.contains("active"), "verification modal must close after submit");
  }
  console.log('✔ 测试用例 2.4 通过！showManualVerificationModal SRE 人工核验全流程符合预期。');

  // --- 2.5 SafeShield 拦截原生 alert ---
  {
    toasts.length = 0;
    context.window.alert("系统任务处理成功");
    assert.ok(toasts.some(t => t.msg === "系统任务处理成功" && t.type === "success"), "hijackNativeAlert must route alert to non-blocking toast");
  }
  console.log('✔ 测试用例 2.5 通过！原生 alert 自动安全护盾转换为非阻塞 Toast 验证通过。');

  console.log('🎉 全部非阻塞模态框与高保真排障弹窗重构看护测试 100% 通过！');
}

run().catch(err => {
  console.error("❌ test_nonblocking_dialogs 运行失败:", err);
  process.exit(1);
});
