require('../../internal/web/static/js/console_timestamp.js');
// tools/js_tests/test_chart_group_adjust_guards.js
// 前端 PUMP 图表分组切换 0ms 瞬切与全局规则保存 (split undefined 异常防御) 自动化看护测试

const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const assert = require("node:assert/strict");

console.log("🚀 开始前端 PUMP 分组微调保存与 0ms 瞬切行为看护测试...");

// 1. 构建高仿真轻量浏览器 Mock 环境
function createMockBrowser() {
  const domElements = new Map();

  function createMockElement(tag = "div", id = "") {
    const classListSet = new Set();
    const children = [];
    const eventListeners = {};

    let _innerHTML = "";
    const el = {
      tagName: tag.toUpperCase(),
      id: id,
      className: "",
      innerText: "",
      get innerHTML() {
        return _innerHTML;
      },
      set innerHTML(val) {
        _innerHTML = val;
        // 清空既有子节点
        while (children.length > 0) {
          const removed = children.pop();
          removed.parentNode = null;
        }
        if (!val || typeof val !== "string") return;
        // 轻量提取 HTML 标签与属性，构建子节点树以供 querySelector 查询
        const tagRegex = /<([a-z0-9]+)([^>]*)>(?:([\s\S]*?)<\/\1>)?/gi;
        let match;
        while ((match = tagRegex.exec(val)) !== null) {
          const tagName = match[1];
          const attrs = match[2];
          const inner = match[3] || "";

          const idMatch = attrs.match(/id=["']([^"']+)["']/i);
          const classMatch = attrs.match(/class=["']([^"']+)["']/i);
          const dataMetricMatch = attrs.match(/data-metric=["']([^"']+)["']/i);

          const child = createMockElement(tagName, idMatch ? idMatch[1] : "");
          if (classMatch) {
            child.className = classMatch[1];
            classMatch[1].split(/\s+/).filter(Boolean).forEach(c => child.classList.add(c));
          }
          if (dataMetricMatch) {
            child.dataset.metric = dataMetricMatch[1];
          }
          child.innerText = inner.replace(/<[^>]+>/g, "").trim();
          el.appendChild(child);

          if (inner.includes("<") && inner.includes(">")) {
            child.innerHTML = inner;
          }
        }
      },
      value: "",
      title: "",
      style: {},
      dataset: {},
      disabled: false,
      checked: false,
      children: children,
      parentNode: null,
      scrollTop: 0,
      scrollHeight: 100,
      clientHeight: 100,
      classList: {
        add: (...cls) => {
          cls.forEach(c => classListSet.add(c));
          el.className = Array.from(classListSet).join(" ");
        },
        remove: (...cls) => {
          cls.forEach(c => classListSet.delete(c));
          el.className = Array.from(classListSet).join(" ");
        },
        toggle: (c, force) => {
          const has = classListSet.has(c);
          const next = force !== undefined ? !!force : !has;
          if (next) classListSet.add(c);
          else classListSet.delete(c);
          el.className = Array.from(classListSet).join(" ");
          return next;
        },
        contains: (c) => {
          if (classListSet.has(c)) return true;
          return (el.className || "").split(/\s+/).includes(c);
        }
      },
      appendChild: (child) => {
        children.push(child);
        child.parentNode = el;
        if (child.id) domElements.set(child.id, child);
        return child;
      },
      removeChild: (child) => {
        const idx = children.indexOf(child);
        if (idx !== -1) children.splice(idx, 1);
        child.parentNode = null;
        return child;
      },
      addEventListener: (type, handler) => {
        if (!eventListeners[type]) eventListeners[type] = [];
        eventListeners[type].push(handler);
      },
      dispatchEvent: (event) => {
        const type = event.type || event;
        if (eventListeners[type]) {
          eventListeners[type].forEach(h => h(event));
        }
        if (el[`on${type}`]) {
          el[`on${type}`](event);
        }
      },
      querySelector: (selector) => {
        return querySelectorHelper(el, selector);
      },
      querySelectorAll: (selector) => {
        return querySelectorAllHelper(el, selector);
      }
    };
    return el;
  }

  function matchSimpleSelector(el, sel) {
    sel = sel.trim();
    if (sel.includes(":checked")) {
      const baseSel = sel.replace(":checked", "");
      return matchSimpleSelector(el, baseSel) && Boolean(el.checked);
    }
    if (sel.startsWith("#")) {
      return el.id === sel.slice(1);
    }
    if (sel.startsWith(".")) {
      const cls = sel.slice(1);
      return el.classList && el.classList.contains(cls);
    }
    return el.tagName === sel.toUpperCase();
  }

  function querySelectorHelper(root, selector) {
    const list = querySelectorAllHelper(root, selector);
    return list.length > 0 ? list[0] : null;
  }

  function querySelectorAllHelper(root, selector) {
    const results = [];
    const queue = [...root.children];
    while (queue.length > 0) {
      const cur = queue.shift();
      if (matchSimpleSelector(cur, selector)) {
        results.push(cur);
      }
      if (cur.children && cur.children.length > 0) {
        queue.push(...cur.children);
      }
    }
    return results;
  }

  function getElementById(id) {
    if (!domElements.has(id)) {
      const newEl = createMockElement("div", id);
      domElements.set(id, newEl);
    }
    return domElements.get(id);
  }

  const localStorageStore = {};
  const sessionStorageStore = {};

  const mockWindow = {
    app: {},
    console: console,
    setTimeout: (fn) => fn(),
    clearTimeout: () => {},
    alert: (msg) => { console.log("[ALERT]", msg); },
    localStorage: {
      getItem: (k) => localStorageStore[k] || null,
      setItem: (k, v) => { localStorageStore[k] = String(v); },
      removeItem: (k) => { delete localStorageStore[k]; }
    },
    sessionStorage: {
      getItem: (k) => sessionStorageStore[k] || null,
      setItem: (k, v) => { sessionStorageStore[k] = String(v); },
      removeItem: (k) => { delete sessionStorageStore[k]; }
    },
    document: {
      getElementById,
      createElement: (tag) => createMockElement(tag),
      querySelector: (sel) => querySelectorHelper({ children: Array.from(domElements.values()) }, sel),
      querySelectorAll: (sel) => querySelectorAllHelper({ children: Array.from(domElements.values()) }, sel),
      body: createMockElement("body", "body")
    }
  };

  mockWindow.window = mockWindow;
  return { mockWindow, domElements, createMockElement };
}

// 2. 加载 core.js 与 charts.js 到虚拟机环境中
function loadChartApp(sandbox) {
  const corePath = path.join(__dirname, "../../internal/web/static/js/modules/core.js");
  const chartsPath = path.join(__dirname, "../../internal/web/static/js/modules/charts.js");
  const coreCode = fs.readFileSync(corePath, "utf8");
  const chartsCode = fs.readFileSync(chartsPath, "utf8");

  // 将常用全局变量挂载至 sandbox 顶层作用域
  sandbox.localStorage = sandbox.localStorage || sandbox.mockWindow?.localStorage || {
    getItem: () => null,
    setItem: () => {},
    removeItem: () => {}
  };
  sandbox.sessionStorage = sandbox.sessionStorage || sandbox.mockWindow?.sessionStorage || {
    getItem: () => null,
    setItem: () => {},
    removeItem: () => {}
  };
  sandbox.document = sandbox.document || sandbox.mockWindow?.document;
  sandbox.window = sandbox;


  vm.createContext(sandbox);
  vm.runInContext(coreCode, sandbox);
  vm.runInContext(chartsCode, sandbox);

  // 预装必要的 mock 方法
  const app = sandbox.app;
  app.showToast = () => {};
  app.openModal = () => {};
  app.closeModal = () => {};
  app.drawChart = () => {};
  app.renderChartLegends = () => {};
  app.renderChartAnomalies = () => {};
  app.updateChartControls = () => {};
  app.renderChartGroupTabs = () => {};
  app.unpinChartTooltip = () => {};
  app.closeSeriesDropdown = () => {};

  return app;
}

async function runGuards() {
  // =========================================================================
  // 看护 1: openChartView 入参容错与防崩看护 (Issue B 根因防护)
  // =========================================================================
  {
    console.log("▶ [Guard 1] openChartView 入参容错与 split of undefined 防御性测试");
    const { mockWindow } = createMockBrowser();
    const app = loadChartApp(mockWindow);

    let fetchAndRenderCalled = 0;
    app.fetchAndRenderChart = async () => {
      fetchAndRenderCalled++;
    };

    // 1.1 模拟缺陷触发：单参数调用 openChartView("node1/pump.log")，filePath 为 undefined
    // 旧版此时在 filePath.split("/").pop() 会直接抛出：TypeError: Cannot read properties of undefined (reading 'split')
    assert.doesNotThrow(() => {
      app.openChartView("node1/pump.log");
    }, "单参数调用 openChartView 不应抛出 TypeError 或任何未捕获异常");

    // 验证自适应纠偏将 filePath 设为了 "node1/pump.log"
    assert.equal(app.activeChartState.filePath, "node1/pump.log", "自适应纠偏应将单参数路径纠偏为 filePath");
    const fileBadge = mockWindow.document.getElementById("chart-matched-file-badge");
    assert.equal(fileBadge.innerText, "pump.log", "文件 Badge 应该正确提取出文件名 pump.log");

    // 1.2 模拟全 undefined 调用 openChartView(undefined, undefined, undefined)
    assert.doesNotThrow(() => {
      app.openChartView(undefined, undefined, undefined);
    }, "全空/undefined 参数调用 openChartView 应优雅降级而不崩溃");
    assert.equal(fileBadge.innerText, "", "undefined filePath 时文件 Badge 应当安全置空为 ''");

    // 1.3 正常 3 参数调用 openChartView("arch-123", "sub/dir/osd_pump.log", "chart_script_pump_default")
    await app.openChartView("arch-123", "sub/dir/osd_pump.log", "chart_script_pump_default");
    assert.equal(app.activeChartState.archiveID, "arch-123");
    assert.equal(app.activeChartState.filePath, "sub/dir/osd_pump.log");
    assert.equal(app.activeChartState.ruleID, "chart_script_pump_default");
    assert.equal(fileBadge.innerText, "osd_pump.log");

    console.log("  ✔ openChartView 各边界入参容错与防御性校验全部通过！");
  }

  // =========================================================================
  // 看护 2: savePumpAdjustGlobally 保存并同步至全局规则全链路看护 (Issue B)
  // =========================================================================
  {
    console.log("▶ [Guard 2] savePumpAdjustGlobally 全局规则保存与 openChartView 重载链路看护");
    const { mockWindow, createMockElement } = createMockBrowser();
    const app = loadChartApp(mockWindow);

    // 构造模拟规则
    const mockRule = {
      id: "chart_script_pump_default",
      name: "PUMP性能打点分析",
      cluster_mappings: []
    };
    app.chartScripts = [mockRule];
    app.activeChartData = {
      script_rule_id: "chart_script_pump_default",
      matched_file: "node1/pump.log",
      title: "存储服务",
      groups: []
    };
    app.activeChartState.archiveID = "arch-batch-99";
    app.activeChartState.filePath = "node1/pump.log";
    app.activeChartState.ruleID = "chart_script_pump_default";

    // 构造 DOM 节点: #pump-adjust-groups-container
    const container = mockWindow.document.getElementById("pump-adjust-groups-container");
    const row1 = createMockElement("div");
    row1.className = "pump-adjust-row";

    const nameInput = createMockElement("input");
    nameInput.className = "pump-adj-name";
    nameInput.value = "核心时延";

    const patternInput = createMockElement("input");
    patternInput.className = "pump-adj-pattern";
    patternInput.value = "^OSD_.*lat.*";

    const cb1 = createMockElement("input");
    cb1.className = "pump-adj-metric-cb";
    cb1.value = "avg";
    cb1.checked = true;

    const cb2 = createMockElement("input");
    cb2.className = "pump-adj-metric-cb";
    cb2.value = "max";
    cb2.checked = true;

    row1.appendChild(nameInput);
    row1.appendChild(patternInput);
    row1.appendChild(cb1);
    row1.appendChild(cb2);
    container.appendChild(row1);

    // 监听 API PUT 请求
    const apiCalls = [];
    app.api = async (url, method, payload) => {
      apiCalls.push({ url, method, payload });
      return {
        ok: true,
        text: async () => "OK",
        json: async () => [mockRule]
      };
    };

    // 监听 openChartView 调用入参
    let openChartArgs = null;
    app.openChartView = async (archId, fPath, rId) => {
      openChartArgs = { archId, fPath, rId };
    };

    // 执行 savePumpAdjustGlobally
    await app.savePumpAdjustGlobally();

    // 验证 API 被正确 PUT 调用
    const putCall = apiCalls.find(c => c.method === "PUT");
    assert.ok(putCall, "必须发起针对规则修改的 PUT 请求");
    assert.equal(putCall.url, "/api/chart-scripts/chart_script_pump_default");
    assert.ok(putCall.payload);
    assert.equal(putCall.payload.cluster_mappings.length, 1);
    assert.equal(putCall.payload.cluster_mappings[0].clusters[0].name, "核心时延");
    assert.equal(JSON.stringify(putCall.payload.cluster_mappings[0].clusters[0].metrics), JSON.stringify(["avg", "max"]));

    // 验证 openChartView 被正确携带 (archiveID, filePath, ruleID) 调用
    assert.ok(openChartArgs, "保存成功后必须重新调用 openChartView 重载图表");
    assert.equal(openChartArgs.archId, "arch-batch-99");
    assert.equal(openChartArgs.fPath, "node1/pump.log");
    assert.equal(openChartArgs.rId, "chart_script_pump_default");

    console.log("  ✔ savePumpAdjustGlobally 规则保存与图表重载传参链路看护通过！");
  }

  // =========================================================================
  // 看护 3: selectChartGroup 0ms 纯前端瞬切看护 (Issue A)
  // =========================================================================
  {
    console.log("▶ [Guard 3] selectChartGroup 0ms 纯前端瞬切看护 (未选点位下零网络请求)");
    const { mockWindow } = createMockBrowser();
    const app = loadChartApp(mockWindow);

    app.activeChartData = {
      matched_file: "node1/pump.log",
      script_rule_id: "chart_script_pump_default",
      series: [],
      groups: [
        { name: "🌟 核心时延", is_user_defined: true },
        { name: "🔥 全部点位 (All)", points: ["pt1", "pt2"] },
        { name: "🚫 过滤点位 (Filtered)", points: ["pt3"] }
      ]
    };
    app.activeChartState.currentGroup = "🌟 核心时延";
    app.activeChartState.allConfirmedSeries = new Set();
    app.activeChartState.filteredConfirmedSeries = new Set();

    let fetchAndRenderCallCount = 0;
    app.fetchAndRenderChart = async () => {
      fetchAndRenderCallCount++;
    };

    // 3.1 首次从自定义聚类分组切换到 "🔥 全部点位 (All)"
    const t0 = Date.now();
    await app.selectChartGroup("🔥 全部点位 (All)");
    const elapsedAll = Date.now() - t0;

    assert.equal(fetchAndRenderCallCount, 0, "切换到全部点位分组初始状态绝不应触发远程拉取");
    assert.equal(app.activeChartState.currentGroup, "🔥 全部点位 (All)");
    assert.equal(app.activeChartState.viewMode, "line");
    assert.ok(elapsedAll < 50, `切换应当在 0ms 瞬切完成，实际耗时 ${elapsedAll}ms`);

    // 3.2 切换到 "🚫 过滤点位 (Filtered)"
    await app.selectChartGroup("🚫 过滤点位 (Filtered)");
    assert.equal(fetchAndRenderCallCount, 0, "切换到过滤点位分组初始状态绝不应触发远程拉取");
    assert.equal(app.activeChartState.currentGroup, "🚫 过滤点位 (Filtered)");

    console.log("  ✔ selectChartGroup 0ms 纯前端瞬切与零网络请求看护通过！");
  }

  // =========================================================================
  // 看护 4: 多选下拉框候选点位解耦看护 (Issue A 内存与渲染解耦)
  // =========================================================================
  {
    console.log("▶ [Guard 4] renderSeriesDropdownOptions 消费 groupMeta.points 候选点位解耦看护");
    const { mockWindow } = createMockBrowser();
    const app = loadChartApp(mockWindow);

    // 模拟包含 1000 个点位名录，但 series 完全为空
    const thousandPoints = [];
    for (let i = 0; i < 1000; i++) {
      thousandPoints.push(`PUMP_metric_point_${i}`);
    }

    app.activeChartData = {
      matched_file: "node1/pump.log",
      script_rule_id: "chart_script_pump_default",
      series: [], // 巨型时序载荷未拉取
      groups: [
        { name: "🔥 全部点位 (All)", points: thousandPoints, unit: "us" }
      ]
    };
    app.activeChartState.currentGroup = "🔥 全部点位 (All)";
    app.activeChartState.allConfirmedSeries = new Set();
    app._tempMultiChecked = new Set();

    // 执行渲染下拉列表
    app.renderSeriesDropdownOptions();

    const listEl = mockWindow.document.getElementById("chart-series-options-list");
    assert.ok(listEl.children.length > 0, "下拉选项列表不应为空");

    // 验证包含 toolbar，且 toolbar 显示点位总数 1000
    const toolbar = listEl.children[0];
    assert.ok(toolbar.innerHTML.includes("1000 个点位"), `工具栏应显示点位总数 1000，实际: ${toolbar.innerHTML}`);

    // 验证点位项按 displayLimit (120) 虚拟渲染，且有“展开更多”按钮
    const optionItems = listEl.children.filter(c => c.className && c.className.includes("chart-select-option") && !c.className.includes("chart-select-option-more"));
    assert.equal(optionItems.length, 120, "首屏应分页限制渲染 120 个条目，避免 DOM 爆炸卡顿");

    const moreBtn = listEl.children.find(c => c.className && c.className.includes("chart-select-option-more"));
    assert.ok(moreBtn, "必须包含展开更多点位按钮");

    console.log("  ✔ renderSeriesDropdownOptions 候选点位解耦与轻量渲染看护通过！");
  }

  // =========================================================================
  // 看护 5: 确认勾选定向下推拉取看护 (Issue A 精准按需加载)
  // =========================================================================
  {
    console.log("▶ [Guard 5] btn-multi-confirm 确认勾选定向下推 fetchTargetPoints 看护");
    const { mockWindow } = createMockBrowser();
    const app = loadChartApp(mockWindow);

    app.activeChartData = {
      matched_file: "node1/pump.log",
      script_rule_id: "chart_script_pump_default",
      series: [],
      groups: [
        { name: "🔥 全部点位 (All)", points: ["OSD_lat_1", "OSD_lat_2", "XNET_flow_1"] }
      ]
    };
    app.activeChartState.currentGroup = "🔥 全部点位 (All)";
    app.activeChartState.allConfirmedSeries = new Set();
    app._tempMultiChecked = new Set(["OSD_lat_1 (avg)", "OSD_lat_1 (max)", "XNET_flow_1"]);

    app.renderSeriesDropdownOptions();

    const listEl = mockWindow.document.getElementById("chart-series-options-list");
    const toolbar = listEl.children[0];
    const confirmBtn = toolbar.querySelector("#btn-multi-confirm");
    assert.ok(confirmBtn, "必须存在确认按钮");

    let requestedPoints = null;
    app.fetchTargetPoints = async (pts) => {
      requestedPoints = pts;
    };

    // 模拟用户点击确认展示
    await confirmBtn.onclick({ stopPropagation: () => {} });

    // 验证定向下推的目标点位精准包含 OSD_lat_1 和 XNET_flow_1
    assert.ok(requestedPoints, "必须调用 fetchTargetPoints");
    assert.equal(JSON.stringify(requestedPoints.sort()), JSON.stringify(["OSD_lat_1", "XNET_flow_1"].sort()));

    // 验证已将所选点位存入 allConfirmedSeries
    assert.equal(app.activeChartState.allConfirmedSeries.size, 3);
    assert.ok(app.activeChartState.allConfirmedSeries.has("OSD_lat_1 (avg)"));
    assert.ok(app.activeChartState.allConfirmedSeries.has("XNET_flow_1"));

    console.log("  ✔ btn-multi-confirm 定向下推按需拉取看护通过！");
  }

  console.log("\n🎉 全部前端 PUMP 分组微调与 0ms 瞬切看护用例 100% 通过！");
}

runGuards().catch(err => {
  console.error("❌ 看护用例执行失败:", err);
  process.exit(1);
});
