require('../../internal/web/static/js/console_timestamp.js');
// test_pump_chart_perf.js
// 前端 PUMP 大规模点位 (1000+ 点位，6000+ 系列) 交互性能与行号回溯基准测试
const assert = require('assert');

console.log(">>> [Perf Test] 开始执行前端 PUMP 1000+ 点位 (6000 系列) 交互性能基准测试...");

// 模拟 1000 个点位，每个点位 6 个指标 (共 6000 个 series)
const numPoints = 1000;
const numTimestamps = 750;
const series = [];
const metrics = ["avg", "max", "min", "sum", "req", "fail"];

for (let p = 0; p < numPoints; p++) {
  const ptName = `pt_stage_cluster_${p}`;
  const isTargetGroup = (p < 20); // 前 20 个为核心时延点位
  const group = isTargetGroup ? "核心时延" : "全量点位";

  for (const m of metrics) {
    const sName = `${ptName} (${m})`;
    const lineNumbers = (m === "avg") ? new Array(numTimestamps).fill(100 + p) : null;
    series.push({
      name: sName,
      target: ptName,
      metric: m,
      group: group,
      data: new Array(numTimestamps).fill(1.23),
      line_numbers: lineNumbers
    });
  }
}

const mockData = {
  matched_file: "pump_storage.log",
  series: series,
  x_axis: { data: new Array(numTimestamps).fill("2026-10-12 14:00:00") }
};

console.log(`>>> 构造完成模拟数据: ${series.length} 个系列, ${numPoints} 个点位`);

// 1. 测试 ensureDataSeriesIndex 构建速度
const t0 = process.hrtime.bigint();

function ensureDataSeriesIndex(data) {
  if (!data || !data.series) return;
  if (data._seriesIndexReady) return;

  const byName = new Map();
  const byTarget = new Map();
  const targetWithLines = new Map();

  for (let i = 0; i < data.series.length; i++) {
    const s = data.series[i];
    if (s.name) byName.set(s.name, s);
    const tgt = s.target || s.Target;
    if (tgt) {
      if (!byTarget.has(tgt)) {
        byTarget.set(tgt, s);
      }
      if (s.line_numbers && s.line_numbers.length > 0) {
        targetWithLines.set(tgt, s);
      }
    }
  }
  data._seriesByName = byName;
  data._seriesByTarget = byTarget;
  data._seriesByTargetWithLines = targetWithLines;
  data._seriesIndexReady = true;
}

ensureDataSeriesIndex(mockData);
const t1 = process.hrtime.bigint();
const buildIndexMs = Number(t1 - t0) / 1e6;
console.log(`✔ 6000 系列 Map 索引构建耗时: ${buildIndexMs.toFixed(3)} ms (要求 < 50ms)`);
assert(buildIndexMs < 50.0, `索引构建耗时过高: ${buildIndexMs}ms`);

// 2. 验证行号回溯能力 (针对无行号的 max 指标，必须回溯命中同点位的 avg 物理行号)
const targetPoint = "pt_stage_cluster_42";
const maxSeriesName = `${targetPoint} (max)`;
const displayItems = [
  { name: maxSeriesName, val: 99.9, rawVal: 99.9, unit: "ms" }
];

const idx = 10;
let targetLine = 0;

for (const it of displayItems) {
  const s = mockData._seriesByName ? mockData._seriesByName.get(it.name) : null;
  if (s && s.line_numbers && idx < s.line_numbers.length && s.line_numbers[idx] > 0 && s.target !== "all") {
    targetLine = s.line_numbers[idx];
    break;
  }
  const tgt = (s && (s.target || s.Target)) || it.name.replace(/\s*\([^)]*\)$/, "").trim();
  if (tgt && mockData._seriesByTargetWithLines && mockData._seriesByTargetWithLines.has(tgt)) {
    const lineSeries = mockData._seriesByTargetWithLines.get(tgt);
    if (lineSeries && lineSeries.line_numbers && idx < lineSeries.line_numbers.length && lineSeries.line_numbers[idx] > 0) {
      targetLine = lineSeries.line_numbers[idx];
      break;
    }
  }
}

assert.strictEqual(targetLine, 100 + 42, `行号回溯失败: 期望 142, 实际 ${targetLine}`);
console.log(`✔ PUMP max/min 无行号指标向同点位 avg 行号回溯校验成功: 准确获取行号 ${targetLine}`);

// 3. 压测 10,000 次悬停行号查询耗时 (对比未优化前 96,000 次 find 会卡顿 200~300ms)
const tHover0 = process.hrtime.bigint();
const iterations = 10000;

for (let iter = 0; iter < iterations; iter++) {
  const probeIdx = iter % numTimestamps;
  let line = 0;
  for (const it of displayItems) {
    const s = mockData._seriesByName.get(it.name);
    if (s && s.line_numbers && probeIdx < s.line_numbers.length && s.line_numbers[probeIdx] > 0) {
      line = s.line_numbers[probeIdx];
      break;
    }
    const tgt = s.target;
    const lineS = mockData._seriesByTargetWithLines.get(tgt);
    if (lineS && probeIdx < lineS.line_numbers.length) {
      line = lineS.line_numbers[probeIdx];
      break;
    }
  }
}

const tHover1 = process.hrtime.bigint();
const totalHoverMs = Number(tHover1 - tHover0) / 1e6;
const perHoverUs = (totalHoverMs / iterations) * 1000;
console.log(`✔ 10,000 次悬停交互探针行号检索耗时: ${totalHoverMs.toFixed(3)} ms (平均单次 ${perHoverUs.toFixed(3)} 微秒)`);
assert(totalHoverMs < 20.0, `悬停查询累计耗时超标: ${totalHoverMs}ms`);

console.log("✔ 前端 PUMP 6000 系列性能基准校验全部通过！");
