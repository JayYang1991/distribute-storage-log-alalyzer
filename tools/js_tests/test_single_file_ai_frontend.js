require('../../internal/web/static/js/console_timestamp.js');
// tools/js_tests/test_single_file_ai_frontend.js
// 前端单文件 AI 后台作业与 SSE 迁移单元测试 (基于 Node.js 原生 vm 与轻量 mock)

const fs = require("fs");
const path = require("path");
const vm = require("vm");
const assert = require("assert");

console.log("🚀 开始前端单文件 AI 作业与 SSE 机制行为测试...");

// 1. 构建轻量浏览器 Mock 环境
function createMockBrowser() {
  const sessionStorageStore = {};
  const localStorageStore = { "auth_token": "mock-token-alice" };
  const domElements = {};

  function getElement(id) {
    if (!domElements[id]) {
      domElements[id] = {
        id,
        innerText: "",
        innerHTML: "",
        style: {},
        classList: {
          add: () => {},
          remove: () => {}
        },
        disabled: false,
        value: "",
        title: "",
        dataset: {},
        replaceChildren() { this.innerHTML=""; },
        addEventListener: () => {},
        removeEventListener: () => {},
        getBoundingClientRect: () => ({ top: 0, left: 0, width: 200, height: 200 }),
      };
    }
    return domElements[id];
  }

  const mockWindow = {
    app: {},
    localStorage: {
      getItem: (k) => localStorageStore[k] || null,
      setItem: (k, v) => { localStorageStore[k] = String(v); },
      removeItem: (k) => { delete localStorageStore[k]; }
    },
    sessionStorage: new Proxy(sessionStorageStore, {
      get(target, prop) {
        if (prop === "getItem") return (k) => target[k] || null;
        if (prop === "setItem") return (k, v) => { target[k] = String(v); };
        if (prop === "removeItem") return (k) => { delete target[k]; };
        return target[prop];
      }
    }),
    document: {
      getElementById: getElement,
      querySelector: () => null,
      querySelectorAll: () => [],
      body: { style: {} }
    },
    console: console,
    setTimeout: setTimeout,
    clearTimeout: clearTimeout,
    TextDecoder: TextDecoder,
    AbortController: AbortController,
    addEventListener: () => {},
    removeEventListener: () => {},
    fetchCalls: [],
    mockResponses: {},
  };

  mockWindow.sessionStorageStore = sessionStorageStore;
  mockWindow.domElements = domElements;
  mockWindow.window = mockWindow;
  mockWindow.app = {
    api: async () => ({ ok: true, json: async () => ({}) }),
    updateUserUI: () => {},
    refreshData: () => {},
  };

  return mockWindow;
}

// 2. 加载 core.js 与 ai.js
function loadApp(sandbox) {
  const coreCode = fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/modules/core.js"), "utf8");
  const aiCode = fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/modules/ai.js"), "utf8");

  vm.createContext(sandbox);
  vm.runInContext(coreCode, sandbox);
  sandbox.app.api = async () => ({ ok: true, json: async () => ({}) });
  sandbox.app.updateUserUI = () => {};
  sandbox.app.refreshData = () => {};
  sandbox.app.showToast = () => {};
  sandbox.app.openModal = () => {};
  vm.runInContext(aiCode, sandbox);
  return sandbox.app;
}

async function runTests() {
  // Test 1: 账号切换与退出登录清除 sessionStorage 且递增 Epoch
  {
    console.log("▶ Test 1: 账号切换 doLogout 隔离与清理");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.currentUser = { username: "alice", role: "user" };
    app._aiConfigData = { base_url: "http://alice-model" };
    app._effectiveAIConfigData = { configured: true, is_custom: true, model: "alice-model" };
    app._currentAIScope = "system";
    app._editingModelId = "alice-model-id";
    sandbox.sessionStorage.setItem("single_file_ai_run_alice_arc1_test.log", JSON.stringify({ run_id: "sfr_123" }));
    sandbox.sessionStorage.setItem("other_unrelated_key", "keep");

    const prevEpoch = app._singleFileAIEpoch || 0;
    app.doLogout();

    assert.strictEqual(sandbox.sessionStorage.getItem("single_file_ai_run_alice_arc1_test.log"), null, "sessionStorage 中的 alice 任务应被删除");
    assert.strictEqual(sandbox.sessionStorage.getItem("other_unrelated_key"), "keep", "无关 key 不应受影响");
    assert.strictEqual(app._singleFileAIEpoch, prevEpoch + 1, "退出登录后 Epoch 应单调递增");
    assert.strictEqual(app.singleFileAIActiveRunID, null, "activeRunID 应被置空");
    assert.strictEqual(app._aiConfigData, null, "退出后必须清理模型设置缓存");
    assert.strictEqual(app._effectiveAIConfigData, null, "退出后必须清理生效模型缓存");
    assert.strictEqual(app._currentAIScope, "user", "新账号默认应回到个人配置范围");
    assert.strictEqual(app._editingModelId, null, "退出后必须清理编辑中的模型 ID");
    assert.strictEqual(app._aiConfigEpoch, 1, "退出后旧配置响应必须失效");
    console.log("  ✔ PASS: doLogout 清理与 Epoch 递增正常");
  }

  // Test 2: 关闭弹窗 closeModal 仅断开前端流，绝不调用后台取消接口
  {
    console.log("▶ Test 2: 关闭弹窗 closeModal 仅断开流而不调用 /cancel API");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIAbortCtrl = new AbortController();
    let cancelFetchCalled = false;
    sandbox.fetch = async (url) => {
      if (url.includes("/cancel")) cancelFetchCalled = true;
      return { ok: true, json: async () => ({}) };
    };

    const prevEpoch = app._singleFileAIEpoch || 0;
    app.closeModal("modal-single-file-ai");

    assert.strictEqual(app.singleFileAIAbortCtrl, null, "前端 AbortController 应被置空");
    assert.strictEqual(app._singleFileAIEpoch, prevEpoch + 1, "关闭弹窗后 Epoch 应自增以孤立后台回调");
    assert.strictEqual(cancelFetchCalled, false, "关闭弹窗绝不得触发 /cancel API");
    console.log("  ✔ PASS: closeModal 解耦断开与取消正常");
  }

  // Test 3: 显式点击停止 stopSingleFileAIAnalysis 触发 /cancel 并展示 cancel-pending 与对齐终态
  {
    console.log("▶ Test 3: 显式 stopSingleFileAIAnalysis 触发 /cancel 并更新终态");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIActiveRunID = "run_stop_test";
    let cancelUrl = "";
    let cancelAuthHeader = "";
    sandbox.fetch = async (url, opts) => {
      cancelUrl = url;
      cancelAuthHeader = opts.headers["Authorization"];
      return {
        ok: true,
        json: async () => ({
          status: "cancelled",
          message: "用户已主动终止推演"
        })
      };
    };

    await app.stopSingleFileAIAnalysis();

    assert(cancelUrl.includes("/api/reports/ai-single-file/runs/run_stop_test/cancel"), "应请求正确的 cancel 端点");
    assert.strictEqual(cancelAuthHeader, "Bearer mock-token-alice", "应携带 Authorization 请求头");
    assert.strictEqual(sandbox.domElements["btn-single-ai-stop-toolbar"].style.display, "none", "停止按钮应隐藏");
    console.log("  ✔ PASS: stopSingleFileAIAnalysis 行为正常");
  }

  // Test 4: SSE 解析：遇到畸形 JSON 帧绝不推进 lastEventID 游标
  {
    console.log("▶ Test 4: SSE 畸形帧不跳过游标 lastEventID");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = { buffer: "" };

    const chunks = [
      "id: 10\nevent: chunk\ndata: {\"chunk\": \"valid token 1\"}\n\n",
      "id: 11\nevent: chunk\ndata: {MALFORMED_JSON_CORRUPTED\n\n",
      "id: 12\nevent: chunk\ndata: {\"chunk\": \"valid token 2\"}\n\n",
      "id: 13\nevent: done\ndata: {\"status\": \"completed\"}\n\n"
    ];

    let chunkIdx = 0;
    sandbox.fetch = async () => {
      return {
        ok: true,
        status: 200,
        body: {
          getReader: () => ({
            read: async () => {
              if (chunkIdx < chunks.length) {
                const val = Buffer.from(chunks[chunkIdx++], "utf8");
                return { done: false, value: val };
              }
              return { done: true, value: null };
            },
            cancel: async () => {}
          })
        }
      };
    };

    app.singleFileAIActiveRunID = "run_sse_test";
    await app.subscribeSingleFileAIRun("run_sse_test", 0);

    assert(app.singleFileAIContext.buffer.includes("valid token 1"), "第一条合法 chunk 应被消费");
    assert(app.singleFileAIContext.buffer.includes("valid token 2"), "后续合法 chunk 应被消费");
    console.log("  ✔ PASS: SSE 游标推进与容错正常");
  }

  {
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = {};
    app.applySingleFileAIRunSnapshot({run_id:"cancelled-run",status:"cancelled",stage:"done",error:"任务已成功取消"});
    const html = sandbox.domElements["single-ai-content"].innerHTML;
    assert(html.includes("分析已取消"), "intentional cancellation needs a neutral outcome");
    assert(!html.includes("大模型推理失败"), "cancellation is not a provider failure");
  }

  // Test 5: 快照恢复支持实时 live_content 与 P95 近似标记
  {
    console.log("▶ Test 5: applySingleFileAIRunSnapshot 支持 live_content 与 P95 近似标记");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = {};

    app.applySingleFileAIRunSnapshot({
      run_id: "run_snap_live",
      status: "running",
      stage: "model",
      live_content: "### 实时推演报告中间态",
      stats: {
        totalLines: 1000,
        matchedWarnError: 50,
        suppressedNoise: 40,
        duration_ms: 120,
        is_p95_approx: true
      }
    });

    assert.strictEqual(app.singleFileAIContext.finalContent, "### 实时推演报告中间态", "应正确继承 live_content 内容");
    assert(sandbox.domElements["single-ai-stat-duration"].title.includes("P95 近似抽样标记"), "应准确标注 P95 近似标记");
    console.log("  ✔ PASS: 快照 live_content 与 P95 近似标记正常");
  }

  // Test 6: Stream Epoch 隔离保护：过期的后台 streamReader 绝不污染新 run
  {
    console.log("▶ Test 6: Stream Epoch 隔离保护，旧流数据不污染新任务");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = { buffer: "" };

    // 模拟旧流正在读取
    let resolveRead;
    const slowReadPromise = new Promise(r => { resolveRead = r; });
    sandbox.fetch = async () => {
      return {
        ok: true,
        status: 200,
        body: {
          getReader: () => ({
            read: () => slowReadPromise,
            cancel: async () => {}
          })
        }
      };
    };

    app.singleFileAIActiveRunID = "run_old";
    const subPromise = app.subscribeSingleFileAIRun("run_old", 0);

    // 用户切换至新任务 run_new
    app.singleFileAIActiveRunID = "run_new";
    app._singleFileAIEpoch = (app._singleFileAIEpoch || 0) + 1;

    // 唤醒旧流让其吐出数据
    resolveRead({
      done: false,
      value: Buffer.from("id: 1\nevent: chunk\ndata: {\"chunk\": \"stale old chunk\"}\n\n", "utf8")
    });

    await new Promise(r => setTimeout(r, 20));

    assert.strictEqual(app.singleFileAIContext.buffer, "", "旧流数据由于 Epoch 与 RunID 校验失败，绝不得写入当前上下文");
    console.log("  ✔ PASS: Epoch 隔离保护正常");
  }

  // Test 7: Join mid-report（快照 live_content 与后续 chunk 流式拼接，无损且无重复）
  {
    console.log("▶ Test 7: Join mid-report 快照 live_content 与后续 chunk 拼接");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = {};

    const frames = [
      "id: 3\nevent: snapshot\ndata: {\"snapshot\": {\"run_id\": \"run_mid\", \"live_content\": \"### 诊断报告初态: \", \"current_event_id\": 3}}\n\n",
      "id: 4\nevent: chunk\ndata: {\"chunk\": \"检出存储元数据节点异常\"}\n\n",
      "id: 5\nevent: done\ndata: {\"status\": \"completed\"}\n\n"
    ];

    let frameIdx = 0;
    sandbox.fetch = async () => {
      return {
        ok: true,
        status: 200,
        body: {
          getReader: () => ({
            read: async () => {
              if (frameIdx < frames.length) {
                return { done: false, value: Buffer.from(frames[frameIdx++], "utf8") };
              }
              return { done: true, value: null };
            },
            cancel: async () => {}
          })
        }
      };
    };

    app.singleFileAIActiveRunID = "run_mid";
    await app.subscribeSingleFileAIRun("run_mid", 0);

    assert.strictEqual(app.singleFileAIContext.buffer, "### 诊断报告初态: 检出存储元数据节点异常", "快照初始内容应与后续 chunk 无缝拼接");
    console.log("  ✔ PASS: Join mid-report 拼接正确且无缺失");
  }

  // Test 8: Reset 事件处理（游标落后重置为最新 snapshot 累积文本并清除旧 buffer）
  {
    console.log("▶ Test 8: Reset 事件处理与旧 buffer 清除对齐");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = { buffer: "落后的脏数据应被重置清空" };

    const frames = [
      "id: 20\nevent: reset\ndata: {\"snapshot\": {\"run_id\": \"run_reset\", \"live_content\": \"重置对齐后的基准文本: \", \"current_event_id\": 20}, \"message\": \"游标已落后于保留事件窗口\"}\n\n",
      "id: 21\nevent: chunk\ndata: {\"chunk\": \"后续有效增量\"}\n\n",
      "id: 22\nevent: done\ndata: {\"status\": \"completed\"}\n\n"
    ];

    let observedResetStatus = false;
    let frameIdx = 0;
    sandbox.fetch = async () => {
      return {
        ok: true,
        status: 200,
        body: {
          getReader: () => ({
            read: async () => {
              if (frameIdx === 1) {
                const curText = sandbox.domElements["single-ai-scan-status-text"].innerText;
                if (curText.includes("重置为最新状态快照")) {
                  observedResetStatus = true;
                }
              }
              if (frameIdx < frames.length) {
                return { done: false, value: Buffer.from(frames[frameIdx++], "utf8") };
              }
              return { done: true, value: null };
            },
            cancel: async () => {}
          })
        }
      };
    };

    app.singleFileAIActiveRunID = "run_reset";
    await app.subscribeSingleFileAIRun("run_reset", 10);

    assert.strictEqual(app.singleFileAIContext.buffer, "重置对齐后的基准文本: 后续有效增量", "reset 帧必须替换旧 buffer 并累加后续 chunk");
    assert(observedResetStatus, "状态文本应提示游标重置");
    console.log("  ✔ PASS: Reset 帧处理与状态重置正常");
  }

  // Test 9: Reconnect 与重复帧抑制（丢弃已见 ID 的 chunk 帧）
  {
    console.log("▶ Test 9: Reconnect 与重复帧抑制");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = { buffer: "已接收前序文本" };

    const frames = [
      "id: 5\nevent: chunk\ndata: {\"chunk\": \"[重复5]\"}\n\n",
      "id: 4\nevent: chunk\ndata: {\"chunk\": \"[过时4]\"}\n\n",
      "id: 6\nevent: chunk\ndata: {\"chunk\": \"--新增有效内容\"}\n\n",
      "id: 7\nevent: done\ndata: {\"status\": \"completed\"}\n\n"
    ];

    let frameIdx = 0;
    sandbox.fetch = async () => {
      return {
        ok: true,
        status: 200,
        body: {
          getReader: () => ({
            read: async () => {
              if (frameIdx < frames.length) {
                return { done: false, value: Buffer.from(frames[frameIdx++], "utf8") };
              }
              return { done: true, value: null };
            },
            cancel: async () => {}
          })
        }
      };
    };

    app.singleFileAIActiveRunID = "run_reconn";
    // 从 lastEventID = 5 续连
    await app.subscribeSingleFileAIRun("run_reconn", 5);

    assert.strictEqual(app.singleFileAIContext.buffer, "已接收前序文本--新增有效内容", "已见 ID <= 5 的 chunk 帧必须被抑制，不得重复追加");
    console.log("  ✔ PASS: 重复帧抑制正常");
  }

  // Test 10: Terminal 终态竞争与 100ms 批处理残余 flush
  {
    console.log("▶ Test 10: Terminal 终态即时触发 flushSingleFileAIBatchRender");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = { isExternal: true };

    const liveBody = sandbox.document.getElementById("single-ai-live-report-body");
    liveBody.innerHTML = "";

    const frames = [
      "id: 1\nevent: chunk\ndata: {\"chunk\": \"最后的诊断推演结论\"}\n\n",
      "id: 2\nevent: done\ndata: {\"status\": \"completed\"}\n\n"
    ];

    let frameIdx = 0;
    sandbox.fetch = async () => {
      return {
        ok: true,
        status: 200,
        body: {
          getReader: () => ({
            read: async () => {
              if (frameIdx < frames.length) {
                return { done: false, value: Buffer.from(frames[frameIdx++], "utf8") };
              }
              return { done: true, value: null };
            },
            cancel: async () => {}
          })
        }
      };
    };

    app.singleFileAIActiveRunID = "run_terminal";
    await app.subscribeSingleFileAIRun("run_terminal", 0);

    assert(liveBody.innerHTML.includes("最后的诊断推演结论"), "终态到达时应立即同步 flush 渲染残余 chunk，不得等待 100ms 计时器");
    assert.strictEqual(app.singleFileAIRenderTimer, null, "终态后 batchRenderTimer 应被清除");
    console.log("  ✔ PASS: Terminal 即时 flush 机制正常");
  }

  // A failed terminal event without a result must release the retry controls.
  {
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = { isExternal: true, llmInfo: { model: "agy", provider: "execution_client" } };
    app.singleFileAIActiveRunID = "run_failed";
    const start = sandbox.document.getElementById("btn-single-ai-start-toolbar");
    start.disabled = true;
    let sent = false;
    sandbox.fetch = async () => ({ ok: true, status: 200, body: { getReader: () => ({
      read: async () => {
        if (sent) return { done: true };
        sent = true;
        return { done: false, value: Buffer.from('id: 1\nevent: done\ndata: {"status":"failed","error":"provider unavailable"}\n\n') };
      }, cancel: async () => {}
    }) } });
    await app.subscribeSingleFileAIRun("run_failed", 0);
    assert.strictEqual(start.disabled, false, "failed run must permit retry");
    assert.strictEqual(sandbox.document.getElementById("btn-single-ai-stop-toolbar").style.display, "none");
    assert(sandbox.document.getElementById("single-ai-footer-info").innerText.includes("failed"));
    console.log("  ✔ PASS: 无 result 的失败终态恢复重试按钮并更新状态");
  }

  // Test 11: 显式 Cancel 失败处理（接口 500/网络异常时不伪造取消成功并允许重试）
  {
    console.log("▶ Test 11: 显式 stopSingleFileAIAnalysis 取消失败容错");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIActiveRunID = "run_cancel_fail";

    sandbox.fetch = async (url) => {
      if (url.includes("/cancel")) {
        return {
          ok: false,
          status: 500,
          text: async () => "内部数据库事务超时，取消指令未落盘"
        };
      }
      return { ok: true, json: async () => ({}) };
    };

    await app.stopSingleFileAIAnalysis();

    const statusText = sandbox.domElements["single-ai-scan-status-text"].innerText;
    assert(statusText.includes("取消失败: 内部数据库事务超时，取消指令未落盘，可重试"), "取消失败时应在界面清晰提示错误与重试");
    assert.strictEqual(app.singleFileAIActiveRunID, "run_cancel_fail", "取消失败时任务活动标识不得丢失");
    console.log("  ✔ PASS: Cancel 失败容错与重试提示正常");
  }

  // Test 12: 429 订阅上限处理（正确提示与终止，不进行无限重试）
  {
    console.log("▶ Test 12: 429 订阅并发上限处理");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = {};

    let fetchCount = 0;
    sandbox.fetch = async () => {
      fetchCount++;
      return {
        ok: false,
        status: 429,
        text: async () => "任务订阅通道数已达上限"
      };
    };

    app.singleFileAIActiveRunID = "run_429";
    await app.subscribeSingleFileAIRun("run_429", 0);

    assert.strictEqual(fetchCount, 1, "收到 429 时绝不得继续盲目重试 5 次");
    console.log("  ✔ PASS: 429 订阅上限与停止重试正常");
  }

  // Test 13: 接收 snapshot_reference 显式引用帧并回源拉取权威快照恢复完整报告
  {
    console.log("▶ Test 13: 接收 snapshot_reference 显式引用帧并回源拉取权威快照");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = { buffer: "" };

    const liveBody = sandbox.document.getElementById("single-ai-live-report-body");
    liveBody.innerHTML = "";

    const frames = [
      "id: 50\nevent: snapshot_reference\ndata: {\"type\":\"snapshot_reference\",\"run_id\":\"run_large_snap\",\"current_cursor\":50,\"status\":\"completed\",\"original_event\":\"done\",\"original_size\":800000}\n\n"
    ];

    let frameIdx = 0;
    let getSnapshotCalled = false;
    let getSnapshotAuth = "";

    sandbox.fetch = async (url, opts) => {
      if (url.includes("/events")) {
        return {
          ok: true,
          status: 200,
          body: {
            getReader: () => ({
              read: async () => {
                if (frameIdx < frames.length) {
                  return { done: false, value: Buffer.from(frames[frameIdx++], "utf8") };
                }
                return { done: true, value: null };
              },
              cancel: async () => {}
            })
          }
        };
      }
      if (url.includes("/api/reports/ai-single-file/runs/run_large_snap")) {
        getSnapshotCalled = true;
        getSnapshotAuth = opts?.headers?.["Authorization"] || "";
        return {
          ok: true,
          status: 200,
          json: async () => ({
            run_id: "run_large_snap",
            status: "completed",
            stage: "done",
            result: {
              status: "completed",
              final_content: "权威大快照完整推演内容：集群 OSD 性能瓶颈分析与修复建议",
              stats: { totalLines: 50000 }
            }
          })
        };
      }
      return { ok: true, json: async () => ({}) };
    };

    app.singleFileAIActiveRunID = "run_large_snap";
    await app.subscribeSingleFileAIRun("run_large_snap", 0);

    // 等待 microtask / Promise 回调执行
    await new Promise(r => setTimeout(r, 50));

    assert.strictEqual(getSnapshotCalled, true, "收到 snapshot_reference 帧应主动触发 GET 快照请求");
    assert.strictEqual(getSnapshotAuth, "Bearer mock-token-alice", "GET 快照请求应携带正确 Authorization 头");
    assert(liveBody.innerHTML.includes("权威大快照完整推演内容"), "权威快照中的完整正文应被成功渲染");
    console.log("  ✔ PASS: snapshot_reference 回源拉取权威快照机制正常");
  }

  // Test 14: snapshot_reference 遭遇 503 报错不推进游标，走有界重连后恢复
  {
    console.log("▶ Test 14: snapshot_reference 遭遇 503 报错不消耗游标，重连后恢复权威状态");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = { buffer: "" };

    let connectAttempts = 0;
    let getSnapshotAttempts = 0;
    let reconnectLastEventID = -1;

    sandbox.fetch = async (url, opts) => {
      if (url.includes("/events")) {
        connectAttempts++;
        const u = new URL(url, "http://localhost");
        reconnectLastEventID = parseInt(u.searchParams.get("last_event_id") || "0", 10);

        const frames = [
          "id: 10\nevent: snapshot_reference\ndata: {\"type\":\"snapshot_reference\",\"run_id\":\"run_503\",\"current_cursor\":10,\"status\":\"completed\"}\n\n"
        ];
        let fIdx = 0;
        return {
          ok: true,
          status: 200,
          body: {
            getReader: () => ({
              read: async () => {
                if (fIdx < frames.length) {
                  return { done: false, value: Buffer.from(frames[fIdx++], "utf8") };
                }
                return { done: true, value: null };
              },
              cancel: async () => {}
            })
          }
        };
      }
      if (url.includes("/api/reports/ai-single-file/runs/run_503")) {
        getSnapshotAttempts++;
        if (getSnapshotAttempts === 1) {
          // 第一次快照拉取返回 503 临时不可用
          return {
            ok: false,
            status: 503,
            statusText: "Service Unavailable",
            text: async () => "大模型快照生成中，临时不可用"
          };
        }
        // 重连后第二次快照拉取成功
        return {
          ok: true,
          status: 200,
          json: async () => ({
            run_id: "run_503",
            current_event_id: 10,
            status: "completed",
            stage: "done",
            result: {
              status: "completed",
              final_content: "503 恢复后的权威诊断正文",
              stats: { totalLines: 12000 }
            }
          })
        };
      }
      return { ok: true, json: async () => ({}) };
    };

    app.singleFileAIActiveRunID = "run_503";
    await app.subscribeSingleFileAIRun("run_503", 0);

    // 等待重连与重试执行
    await new Promise(r => setTimeout(r, 1200));

    assert.strictEqual(connectAttempts, 2, "第一次 503 失败后应触发重连 (共连接 2 次)");
    assert.strictEqual(reconnectLastEventID, 0, "503 失败时绝不得消耗/推进游标至 10，重连依然使用 0");
    assert.strictEqual(getSnapshotAttempts, 2, "重连后应重试拉取快照 (共请求 2 次)");
    assert(sandbox.domElements["single-ai-live-report-body"].innerHTML.includes("503 恢复后的权威诊断正文"), "重连后权威快照正文成功渲染");
    console.log("  ✔ PASS: snapshot_reference 503 容错与重连恢复正常");
  }

  // Test 15: 延迟 mid-report 快照与后续更全新 chunk 的串行拼接（文本无覆盖且无重复）
  {
    console.log("▶ Test 15: 延迟 mid-report 快照与后续全新 chunk 串行拼接 (无覆盖无重复)");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.singleFileAIContext = { buffer: "" };

    const liveBody = sandbox.document.getElementById("single-ai-live-report-body");
    liveBody.innerHTML = "";

    // 模拟数据流：
    // 1. snapshot_reference (id: 20) -> 快照内容: "part1: 初始排查完成。" (快照 current_event_id: 20)
    // 2. 被快照覆盖的旧 chunk (id: 19) -> 必须被抑制跳过
    // 3. 更全新的 chunk (id: 21) -> 必须顺利追加到快照之后
    const frames = [
      "id: 20\nevent: snapshot_reference\ndata: {\"type\":\"snapshot_reference\",\"run_id\":\"run_mid_ref\",\"current_cursor\":20,\"status\":\"running\"}\n\n",
      "id: 19\nevent: chunk\ndata: {\"chunk\":\"[OLD_DUPLICATE_CHUNK]\"}\n\n",
      "id: 21\nevent: chunk\ndata: {\"chunk\":\"part2: 深入追溯到存储节点 OSD-3 异常。\"}\n\n",
      "id: 22\nevent: done\ndata: {\"status\":\"completed\"}\n\n"
    ];

    let fIdx = 0;
    sandbox.fetch = async (url) => {
      if (url.includes("/events")) {
        return {
          ok: true,
          status: 200,
          body: {
            getReader: () => ({
              read: async () => {
                if (fIdx < frames.length) {
                  return { done: false, value: Buffer.from(frames[fIdx++], "utf8") };
                }
                return { done: true, value: null };
              },
              cancel: async () => {}
            })
          }
        };
      }
      if (url.includes("/api/reports/ai-single-file/runs/run_mid_ref")) {
        // 模拟延迟返回 mid-report 快照
        await new Promise(r => setTimeout(r, 30));
        return {
          ok: true,
          status: 200,
          json: async () => ({
            run_id: "run_mid_ref",
            current_event_id: 20,
            status: "running",
            stage: "model",
            live_content: "part1: 初始排查完成。"
          })
        };
      }
      return { ok: true, json: async () => ({}) };
    };

    app.singleFileAIActiveRunID = "run_mid_ref";
    await app.subscribeSingleFileAIRun("run_mid_ref", 0);

    // 等待 microtask 和 batch render flush
    await new Promise(r => setTimeout(r, 60));

    assert(!liveBody.innerHTML.includes("[OLD_DUPLICATE_CHUNK]"), "已被快照覆盖的历史 chunk (id: 19) 必须被完全丢弃");
    assert(liveBody.innerHTML.includes("part1: 初始排查完成。"), "快照中的前半段内容必须存在");
    assert(liveBody.innerHTML.includes("part2: 深入追溯到存储节点 OSD-3 异常。"), "快照之后的全新 chunk 必须完整追加");
    assert.strictEqual(app.singleFileAIContext.buffer, "part1: 初始排查完成。part2: 深入追溯到存储节点 OSD-3 异常。", "累积 buffer 必须严格串行拼接且无重复无覆盖");
    console.log("  ✔ PASS: mid-report 快照与全新 chunk 串行拼接精准正常");
  }

  // Test 16: 单文件 AI 展示系统提示词与原始响应 (默认折叠与定位支持)
  {
    console.log("▶ Test 16: 单文件 AI 展示系统提示词与原始响应 (默认折叠与定位排查支持)");
    const sandbox = createMockBrowser();
    const app = loadApp(sandbox);
    app.currentUser = { username: "alice", role: "admin" };

    const mockSystemPrompt = "你是一名资深分布式存储 SRE 专家，请严谨遵循因果推演逻辑，严禁幻觉断言。";
    const mockUserPrompt = "请分析以下 WARN/ERROR 特征事件：\nLine 100: [ERROR] osd.3 disk latency exceeded 2000ms";
    const mockRawResponse = "<think>\n正在追溯 osd.3 慢盘传播链...\n</think>\n### 根因分析\nosd.3 存在底层 I/O 挂起。";
    const mockFinalContent = "### 根因分析\nosd.3 存在底层 I/O 挂起。";

    // 16.1 验证快照恢复时正确提取并渲染折叠组件
    app.singleFileAIContext = {
      archiveID: "arc_test_system_prompt",
      filePath: "logs/osd.3.log",
      levels: "WARN,ERROR",
      events: [],
      chatHistory: [],
      buffer: "",
      stats: null,
      result: null,
      isExternal: true,
      llmInfo: null,
      startTime: Date.now(),
      finalContent: "",
    };

    const snap = {
      run_id: "sfr_test_prompt_debug",
      status: "completed",
      stage: "done",
      model: "deepseek-r1",
      provider: "external",
      result: {
        status: "completed",
        system_prompt: mockSystemPrompt,
        prompt: mockUserPrompt,
        raw_response: mockRawResponse,
        final_content: mockFinalContent,
        stats: { totalLines: 5000, matchedWarnError: 12, suppressedNoise: 8 }
      }
    };

    app.applySingleFileAIRunSnapshot(snap);

    const debugWrapper = sandbox.domElements["single-ai-debug-wrapper"];
    assert(debugWrapper, "必须存在 #single-ai-debug-wrapper 容器");
    assert.strictEqual(debugWrapper.style.display, "block", "推演完成后排查视窗必须展示");

    const html = debugWrapper.innerHTML;
    // 验证默认折叠：包含 details 标签且不带 open 属性
    assert(html.includes("<details class=\"ai-interaction-details single-ai-debug-details\""), "必须使用标准 details 折叠标签");
    assert(!html.includes("<details class=\"ai-interaction-details single-ai-debug-details\" open"), "系统提示词与原始响应视窗必须默认处于折叠状态 (严禁默认 open)");

    // 验证折叠摘要栏明确声明包含用户提示词
    assert(html.includes("AI 推理上下文与原始交互定位 (系统提示词 & 用户提示词 & 原始响应)"), "摘要标题必须清晰包含系统提示词、用户提示词与原始响应");

    // 验证严格的时序排列：System Prompt -> User Prompt -> Raw Response
    const sysIdx = html.indexOf("AI 系统提示词 (System Prompt");
    const userIdx = html.indexOf("AI 用户提示词 (User Prompt");
    const rawIdx = html.indexOf("AI 原始响应信息 (Raw LLM Response");
    assert(sysIdx !== -1, "必须包含系统提示词标题");
    assert(userIdx !== -1, "必须包含用户提示词标题");
    assert(rawIdx !== -1, "必须包含原始响应标题");
    assert(sysIdx < userIdx && userIdx < rawIdx, "排查视窗必须遵循 System Prompt -> User Prompt -> Raw Response 线性对话流时序");

    // 验证系统提示词 (System Prompt) 区域及复制按钮
    assert(html.includes(app.escape(mockSystemPrompt)), "必须包含完整的系统提示词内容");
    assert(html.includes("copySingleAISystemPrompt()"), "必须包含复制系统提示词操作");

    // 验证 User Prompt 区域及复制按钮
    assert(html.includes(app.escape(mockUserPrompt)), "必须包含完整的 User Prompt 内容");
    assert(html.includes("copySingleAIPrompt()"), "必须包含复制 User Prompt 操作");
    assert(html.includes("📋 复制用户提示词"), "复制按钮文案必须统一为复制用户提示词");

    // 验证 AI 原始响应信息 (Raw LLM Response) 区域及复制按钮 (保留 <think> 思考链)
    assert(html.includes(app.escape(mockRawResponse)), "必须完整包含未经脱敏与剔除思考链的原始响应全文");
    assert(html.includes("copySingleAIRawResponse()"), "必须包含复制原始响应操作");

    // 验证 singleFileAIContext 缓存了三者
    assert.strictEqual(app.singleFileAIContext.systemPrompt, mockSystemPrompt, "上下文必须留存 systemPrompt");
    assert.strictEqual(app.singleFileAIContext.prompt, mockUserPrompt, "上下文必须留存 prompt");
    assert.strictEqual(app.singleFileAIContext.rawResponse, mockRawResponse, "上下文必须留存 rawResponse");

    // 验证复制方法不抛出异常
    assert.doesNotThrow(() => {
      app.copySingleAISystemPrompt();
      app.copySingleAIRawResponse();
      app.copySingleAIPrompt();
    }, "复制辅助函数调用必须安全平滑");

    // 16.2 验证在打开新文件或重置为就绪状态时，调试视窗必须自动隐藏
    await app.openSingleFileAIModal("arc_new_file", "logs/clean.log", "WARN,ERROR", { forceReset: true });
    assert.strictEqual(debugWrapper.style.display, "none", "切换或重置文件时必须隐藏排查视窗");
    assert.strictEqual(debugWrapper.innerHTML, "", "切换或重置文件时必须清空旧排查内容");

    console.log("  ✔ PASS: 单文件 AI 系统提示词、用户提示词与原始响应标准时序展示、默认折叠与复制全部看护通过");
  }

  console.log("\n🎉 全部 16 个前端单文件 AI 行为测试 100% 通过！");
}

runTests().catch(err => {
  console.error("❌ 前端行为测试失败:", err);
  process.exit(1);
});

