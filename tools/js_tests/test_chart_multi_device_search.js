require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const context = {
    window: { app: {} },
    document: {
      getElementById: () => null,
      createElement: () => ({ innerHTML: '', innerText: '', appendChild: () => {} }),
      querySelectorAll: () => []
    },
    console
  };
  vm.createContext(context);
  const scriptPath = path.join(__dirname, '../../internal/web/static/js/modules/charts.js');
  vm.runInContext(fs.readFileSync(scriptPath, 'utf8'), context);

  const app = context.window.app;

  // 1. 测试 Token 解析器 parseChartSearchTokens
  assert.equal(app.parseChartSearchTokens(''), null, '空字符串应返回 null');
  assert.equal(app.parseChartSearchTokens('   '), null, '纯空白应返回 null');

  // 单词子串
  const tSingle = app.parseChartSearchTokens('cpu0');
  assert.equal(tSingle.length, 1);
  assert.equal(tSingle[0].type, 'substring');
  assert.equal(tSingle[0].val, 'cpu0');

  // 逗号分隔
  const tComma = app.parseChartSearchTokens('cpu0, cpu1, cpu5');
  assert.equal(tComma.length, 3);
  assert.equal(tComma[0].val, 'cpu0');
  assert.equal(tComma[1].val, 'cpu1');
  assert.equal(tComma[2].val, 'cpu5');

  // 空格、中文逗号、分号、竖线分隔
  const tMixedDelim = app.parseChartSearchTokens('cpu0 cpu1，cpu2;cpu3|cpu4');
  assert.equal(tMixedDelim.length, 5);
  assert.deepEqual(tMixedDelim.map(t => t.val), ['cpu0', 'cpu1', 'cpu2', 'cpu3', 'cpu4']);

  // 纯数字匹配
  const tNumbers = app.parseChartSearchTokens('0, 2, 15');
  assert.equal(tNumbers.length, 3);
  assert.equal(tNumbers[0].type, 'number');
  assert.equal(tNumbers[0].num, 0);
  assert.equal(tNumbers[1].num, 2);
  assert.equal(tNumbers[2].num, 15);

  // 闭区间范围匹配 (支持 cpu0-cpu3, 0-7, 4~15, 0到3 等常见格式)
  const tRange1 = app.parseChartSearchTokens('cpu0-cpu3');
  assert.equal(tRange1[0].type, 'range');
  assert.equal(tRange1[0].min, 0);
  assert.equal(tRange1[0].max, 3);

  const tRange2 = app.parseChartSearchTokens('0-7');
  assert.equal(tRange2[0].type, 'range');
  assert.equal(tRange2[0].min, 0);
  assert.equal(tRange2[0].max, 7);

  const tRange3 = app.parseChartSearchTokens('cpu8~15');
  assert.equal(tRange3[0].type, 'range');
  assert.equal(tRange3[0].min, 8);
  assert.equal(tRange3[0].max, 15);

  const tRangeReversed = app.parseChartSearchTokens('7-4');
  assert.equal(tRangeReversed[0].type, 'range');
  assert.equal(tRangeReversed[0].min, 4);
  assert.equal(tRangeReversed[0].max, 7);

  // 通配符匹配
  const tWild = app.parseChartSearchTokens('sda*, nvme?n1');
  assert.equal(tWild[0].type, 'regex');
  assert.ok(tWild[0].regex.test('sda'));
  assert.ok(tWild[0].regex.test('sda1'));
  assert.ok(!tWild[0].regex.test('sdb'));
  assert.ok(tWild[1].regex.test('nvme0n1'));
  assert.ok(!tWild[1].regex.test('nvme00n1'));

  // 2. 测试 matchesChartSearchTokens
  const tokensMixed = app.parseChartSearchTokens('0, 2, 4-7, cpu10');
  assert.equal(app.matchesChartSearchTokens('cpu0', tokensMixed, true), true, '0 应精准匹配 cpu0');
  assert.equal(app.matchesChartSearchTokens('cpu1', tokensMixed, true), false, 'cpu1 未被指定，应不匹配');
  assert.equal(app.matchesChartSearchTokens('cpu2', tokensMixed, true), true, '2 应匹配 cpu2');
  assert.equal(app.matchesChartSearchTokens('cpu3', tokensMixed, true), false, 'cpu3 应不匹配');
  assert.equal(app.matchesChartSearchTokens('cpu4', tokensMixed, true), true, '4 应在 4-7 范围内匹配');
  assert.equal(app.matchesChartSearchTokens('cpu5', tokensMixed, true), true, '5 应在 4-7 范围内匹配');
  assert.equal(app.matchesChartSearchTokens('cpu7', tokensMixed, true), true, '7 应在 4-7 范围内匹配');
  assert.equal(app.matchesChartSearchTokens('cpu8', tokensMixed, true), false, '8 超出 4-7 范围');
  assert.equal(app.matchesChartSearchTokens('cpu10', tokensMixed, true), true, 'cpu10 精准匹配');

  // 防误判：纯数字 0 不应误判命中包含 0 的其他数字（如 cpu10, cpu20）
  const tokenZeroOnly = app.parseChartSearchTokens('0');
  assert.equal(app.matchesChartSearchTokens('cpu0', tokenZeroOnly, true), true);
  assert.equal(app.matchesChartSearchTokens('cpu10', tokenZeroOnly, true), false, '0 不得误匹配 cpu10');
  assert.equal(app.matchesChartSearchTokens('cpu20', tokenZeroOnly, true), false, '0 不得误匹配 cpu20');

  // 3. 测试热力图核心索引过滤 getVisibleHeatmapCoreIndices
  app.activeChartState = {
    selectedSeries: '__all__',
    coreBatch: 'all',
    coreSortMode: 'index',
    heatmapSort: 'default',
    searchKeyword: ''
  };
  app.activeChartData = {
    heatmap: {
      cores: ['cpu0', 'cpu1', 'cpu2', 'cpu3', 'cpu4', 'cpu5', 'cpu6', 'cpu7']
    }
  };

  // 空搜索词应返回全部 8 个核
  assert.deepEqual(app.getFilteredAndSortedHeatmapRows(), [0, 1, 2, 3, 4, 5, 6, 7]);

  // 逗号筛选多个 CPU
  app.activeChartState.searchKeyword = 'cpu0, cpu2, cpu5';
  assert.deepEqual(app.getFilteredAndSortedHeatmapRows(), [0, 2, 5], '逗号分隔多 CPU 检索应命中 cpu0, cpu2, cpu5');

  // 空格筛选多个 CPU
  app.activeChartState.searchKeyword = 'cpu1 cpu3';
  assert.deepEqual(app.getFilteredAndSortedHeatmapRows(), [1, 3], '空格分隔多 CPU 检索应命中 cpu1, cpu3');

  // 纯数字简写筛选
  app.activeChartState.searchKeyword = '0, 4, 7';
  assert.deepEqual(app.getFilteredAndSortedHeatmapRows(), [0, 4, 7], '纯数字简写应命中 cpu0, cpu4, cpu7');

  // 范围筛选 0-3
  app.activeChartState.searchKeyword = '0-3';
  assert.deepEqual(app.getFilteredAndSortedHeatmapRows(), [0, 1, 2, 3], '0-3 范围应命中 cpu0 到 cpu3');

  // cpu 前缀范围筛选 cpu4-cpu6
  app.activeChartState.searchKeyword = 'cpu4-cpu6';
  assert.deepEqual(app.getFilteredAndSortedHeatmapRows(), [4, 5, 6], 'cpu4-cpu6 范围应命中 cpu4 到 cpu6');

  // 组合混合检索: 0, 2, 5-7
  app.activeChartState.searchKeyword = '0, 2, 5-7';
  assert.deepEqual(app.getFilteredAndSortedHeatmapRows(), [0, 2, 5, 6, 7], '组合检索应命中 [0, 2, 5, 6, 7]');

  // 4. 测试磁盘热力图多设备过滤
  app.activeChartData = {
    heatmap: {
      cores: ['sda', 'sdb', 'sdc', 'nvme0n1', 'nvme1n1'],
      device_summaries: [{ peak_util: 50 }, { peak_util: 60 }]
    }
  };
  app.activeChartState.searchKeyword = 'sda, sdc';
  assert.deepEqual(app.getFilteredAndSortedHeatmapRows(), [0, 2], '磁盘热力图多设备检索应命中 sda, sdc');

  app.activeChartState.searchKeyword = 'nvme*';
  assert.deepEqual(app.getFilteredAndSortedHeatmapRows(), [3, 4], '磁盘热力图通配符检索应命中 nvme0n1, nvme1n1');

  // 5. 测试折线图 getVisibleSeries 多设备检索
  app.activeChartData = {
    series: [
      { name: 'cpu0 (%util)', target: 'cpu0', metric: '%util', data: [10, 20] },
      { name: 'cpu1 (%util)', target: 'cpu1', metric: '%util', data: [15, 25] },
      { name: 'cpu2 (%util)', target: 'cpu2', metric: '%util', data: [30, 40] },
      { name: 'cpu3 (%util)', target: 'cpu3', metric: '%util', data: [5, 10] }
    ]
  };
  app.activeChartState.searchKeyword = '0, 2';
  app.activeChartState.currentGroup = '__all__';
  app.getGroupAllSeries = () => app.activeChartData.series;

  const visible = app.getVisibleSeries();
  assert.equal(visible.length, 2);
  assert.equal(visible[0].target, 'cpu0');
  assert.equal(visible[1].target, 'cpu2');

  // 范围筛选折线图
  app.activeChartState.searchKeyword = '1-3';
  const visibleRange = app.getVisibleSeries();
  assert.equal(visibleRange.length, 3);
  assert.deepEqual(visibleRange.map(s => s.target), ['cpu1', 'cpu2', 'cpu3']);

  // 6. 测试 CPU 热力图下钻默认继承对应指标并支持跨 CPU 同指标对比
  // 模拟从 128 核热力图 (kernel 维度) 下钻至 cpu37
  app.activeChartState = {
    coreDrilldown: 'cpu37',
    viewMode: 'line',
    currentGroup: '',
    selectedSeries: '__all__',
    searchKeyword: '',
    metricDimension: 'kernel',
    drilldownCompareCores: new Set(['cpu37', 'all']),
    drilldownAllMetricsMode: false
  };

  const sampleTimestamps = ['10:00:01', '10:00:02', '10:00:03'];
  app.activeChartData = {
    x_axis: { data: sampleTimestamps },
    available_points: ['cpu0', 'cpu1', 'cpu2', 'cpu37', 'cpu38'],
    heatmap: {
      cores: ['cpu0', 'cpu1', 'cpu2', 'cpu37', 'cpu38'],
      core_summaries: [
        { core: 'cpu0', peak_util: 20, peak_sys: 5, peak_iowait: 2, peak_usr: 10 },
        { core: 'cpu1', peak_util: 45, peak_sys: 25, peak_iowait: 5, peak_usr: 15 },
        { core: 'cpu2', peak_util: 80, peak_sys: 60, peak_iowait: 8, peak_usr: 12 },
        { core: 'cpu37', peak_util: 95, peak_sys: 70, peak_iowait: 10, peak_usr: 15 },
        { core: 'cpu38', peak_util: 30, peak_sys: 15, peak_iowait: 3, peak_usr: 12 }
      ],
      dimensions: {
        kernel: {
          matrix: [
            [5, 5, 5],      // cpu0
            [20, 25, 20],   // cpu1
            [50, 60, 55],   // cpu2
            [65, 70, 60],   // cpu37
            [10, 15, 12]    // cpu38
          ]
        },
        util: {
          matrix: [
            [20, 20, 20],
            [40, 45, 40],
            [75, 80, 78],
            [90, 95, 92],
            [25, 30, 28]
          ]
        }
      }
    },
    series: [
      { name: 'all 整体综合利用率 (全局基准)', target: 'all', metric: '%util', data: [35, 40, 38] },
      { name: 'cpu37 综合利用率 (%util)', target: 'cpu37', metric: '%util', data: [90, 95, 92] },
      { name: 'cpu37 系统内核态占比 (%sys)', target: 'cpu37', metric: '%sys', data: [65, 70, 60] },
      { name: 'cpu37 软中断处理 (%soft)', target: 'cpu37', metric: '%soft', data: [5, 6, 5] },
      { name: 'cpu37 硬中断处理 (%irq)', target: 'cpu37', metric: '%irq', data: [1, 2, 1] },
      { name: 'cpu37 用户态占比 (%usr)', target: 'cpu37', metric: '%usr', data: [15, 15, 15] },
      { name: 'cpu37 I/O等待时间占比 (%iowait)', target: 'cpu37', metric: '%iowait', data: [9, 10, 9] },
      { name: 'cpu1 系统内核态占比 (%sys)', target: 'cpu1', metric: '%sys', data: [20, 25, 20] },
      { name: 'cpu2 系统内核态占比 (%sys)', target: 'cpu2', metric: '%sys', data: [50, 60, 55] }
    ]
  };
  app.getGroupAllSeries = () => app.activeChartData.series;

  // 6.1 验证下钻默认行为：仅展示当前热力图维度 (kernel: %sys, %soft, %irq) 且仅展示当前下钻核 (cpu37) 与全局基准
  // 其他 CPU (cpu0, cpu1, cpu2, cpu38) 默认不勾选、不展示
  const defaultVisible = app.getVisibleSeries();
  const visibleTargets = Array.from(new Set(defaultVisible.map(s => s.target)));
  assert.deepEqual(visibleTargets.sort(), ['all', 'cpu37'], '默认下钻仅展示当前核与全局基准，其他核心默认不展示');

  const visibleMetrics = Array.from(new Set(defaultVisible.map(s => s.metric)));
  assert.ok(visibleMetrics.includes('%sys'), '应展示当前内核维度指标 %sys');
  assert.ok(visibleMetrics.includes('%soft'), '应展示当前内核维度指标 %soft');
  assert.ok(!visibleMetrics.includes('%usr'), '非当前维度的用户态指标不应展示');
  assert.ok(!visibleMetrics.includes('%iowait'), '非当前维度的IO指标不应展示');

  // 6.2 验证选择其他 CPU (例如勾选 cpu1)：横向叠加 cpu1 同指标对比折线
  app.activeChartState.drilldownCompareCores.add('cpu1');
  const comparedVisible = app.getVisibleSeries();
  const comparedTargets = Array.from(new Set(comparedVisible.map(s => s.target)));
  assert.deepEqual(comparedTargets.sort(), ['all', 'cpu1', 'cpu37'], '勾选 cpu1 后应同维展示 all, cpu1, cpu37');
  const cpu1Series = comparedVisible.filter(s => s.target === 'cpu1');
  assert.equal(cpu1Series.length, 1);
  assert.equal(cpu1Series[0].metric, '%sys');

  // 6.3 验证展开单核全量指标归因模式 (drilldownAllMetricsMode = true)
  app.activeChartState.drilldownAllMetricsMode = true;
  const allMetricsVisible = app.getVisibleSeries();
  const allTargetsInMode = Array.from(new Set(allMetricsVisible.map(s => s.target)));
  assert.deepEqual(allTargetsInMode.sort(), ['all', 'cpu37'], '全量归因模式仅展示单核 cpu37 与 all');
  const cpu37MetricsInMode = allMetricsVisible.filter(s => s.target === 'cpu37').map(s => s.metric);
  assert.ok(cpu37MetricsInMode.includes('%util'));
  assert.ok(cpu37MetricsInMode.includes('%sys'));
  assert.ok(cpu37MetricsInMode.includes('%usr'));
  assert.ok(cpu37MetricsInMode.includes('%iowait'));

  // 6.4 恢复同维对比模式并切换维度至 util
  app.activeChartState.drilldownAllMetricsMode = false;
  app.activeChartState.metricDimension = 'util';
  app.activeChartState.drilldownCompareCores = new Set(['cpu37', 'all']);
  const utilVisible = app.getVisibleSeries();
  assert.equal(utilVisible.length, 2);
  assert.deepEqual(utilVisible.map(s => s.target).sort(), ['all', 'cpu37']);
  assert.ok(utilVisible.every(s => s.metric === '%util'));

  // 6.5 验证从缓存热力图即时合成缺失核心系列 (0ms 离线动态补充)
  app.activeChartState.drilldownCompareCores.add('cpu0'); // cpu0 在 data.series 中不存在，但在 heatmap.matrix 中存在
  app.ensureDrilldownSeriesSynthesized();
  const synthesizedCore0 = app.activeChartData.series.find(s => s.target === 'cpu0');
  assert.ok(synthesizedCore0, '应成功从热力图矩阵动态合成 cpu0 曲线');
  assert.deepEqual(synthesizedCore0.data, [20, 20, 20], '合成的数据应与热力图矩阵行数据一致');

  // 6.6 验证快捷操作 Top 3 峰值核与仅看当前核
  app.activeChartState.metricDimension = 'kernel';
  app.selectTopCoresForComparison(3);
  // 在 kernel 维度峰值最高的是 cpu37(70), cpu2(60), cpu1(25)
  assert.ok(app.activeChartState.drilldownCompareCores.has('cpu2'), 'Top 3 应包含高内核态峰值核 cpu2');
  assert.ok(app.activeChartState.drilldownCompareCores.has('cpu1'), 'Top 3 应包含高内核态峰值核 cpu1');

  app.resetToOnlyDrillCore();
  assert.deepEqual(Array.from(app.activeChartState.drilldownCompareCores).sort(), ['all', 'cpu37'], '重置后仅保留当前下钻核与全局基准');

  console.log('✔ CPU Heatmap & Chart multi-device/multi-CPU and range search tests passed 100%!');
}

run().catch(err => {
  console.error('Test failed:', err);
  process.exit(1);
});
