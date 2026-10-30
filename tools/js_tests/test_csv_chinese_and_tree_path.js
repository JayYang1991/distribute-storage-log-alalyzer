const fs = require('fs');
const path = require('path');
const vm = require('vm');
const assert = require('assert');

const csvJsPath = path.resolve(__dirname, '../../internal/web/static/js/modules/csv.js');
const viewerJsPath = path.resolve(__dirname, '../../internal/web/static/js/modules/viewer.js');

const csvCode = fs.readFileSync(csvJsPath, 'utf-8');
const viewerCode = fs.readFileSync(viewerJsPath, 'utf-8');

const context = {
  window: {},
  document: {
    getElementById: () => null,
    querySelector: () => null,
    querySelectorAll: () => [],
    createElement: () => ({ style: {}, classList: { add() {}, remove() {} } }),
  },
  app: {
    isInternalIndexFile(p) {
      if (!p) return false;
      return p.endsWith('.lidx') || p.endsWith('.bloom') || p.endsWith('.idx') || p.startsWith('.sec_');
    },
  },
  console: console,
};
context.window.app = context.app;
vm.createContext(context);
vm.runInContext(csvCode, context);
vm.runInContext(viewerCode, context);

const app = context.app;

// 1. 测试 parseCSV 处理中文内容及 UTF-8 BOM
const csvTextWithBom = "\uFEFF序号,指标名称,状态,说明\n1,磁盘I/O延迟,正常,系统运行平稳\n2,心跳超时,告警,\"集群心跳重试\n已自动恢复\"\n";
const parsed = app.parseCSV(csvTextWithBom);

assert.strictEqual(parsed.headers.length, 4, "必须解析出 4 个表头列");
assert.strictEqual(parsed.headers[0], "序号", "首列表头不能携带 \\ufeff BOM 字符");
assert.strictEqual(parsed.headers[1], "指标名称", "指标名称中文必须完整");
assert.strictEqual(parsed.rows.length, 2, "必须解析出 2 条数据记录");
assert.strictEqual(parsed.rows[0][1], "磁盘I/O延迟", "第一条记录中文内容必须正确");
assert.strictEqual(parsed.rows[1][2], "告警", "第二条记录告警状态必须正确");
assert.ok(parsed.rows[1][3].includes("集群心跳重试"), "跨行单元格内容中文必须正确保留");

// 2. 测试 buildFileTree 树形构造（中文目录与斜杠规范）
const files = [
  { relative_path: "集群监控目录/节点指标.csv", size: 1024, is_directory: false },
  { relative_path: "集群监控目录/sub_node/system.log", size: 2048, is_directory: false },
  { relative_path: "系统总览.md", size: 512, is_directory: false },
];

const root = app.buildFileTree(files);
assert.ok(root.children["集群监控目录"], "必须正确解析中文父目录节点");
assert.strictEqual(root.children["集群监控目录"].isDirectory, true, "父节点必须为目录");
assert.ok(root.children["集群监控目录"].children["节点指标.csv"], "必须包含节点指标.csv 子节点");
assert.strictEqual(root.children["集群监控目录"].children["节点指标.csv"].isDirectory, false, "csv 节点必须为文件");
assert.ok(root.children["系统总览.md"], "根层级中文文件必须存在");

console.log("✔ test_csv_chinese_and_tree_path.js: 前端 CSV 中文解析与文件树路径测试 100% 通过！");
