const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const filePath = path.resolve(__dirname, '../../internal/web/static/js/modules/embedding_tei.js');
const code = fs.readFileSync(filePath, 'utf8');

const app = {
  escapeHtml(str) {
    return String(str || '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  }
};

const sandbox = {
  window: { app },
  document: {},
  navigator: {},
  alert: () => {},
  console
};
vm.createContext(sandbox);
vm.runInContext(code, sandbox);

// 1. Verify chunk range calculation for large model file (10MB with 4MB chunk)
const ranges = app.computeChunkRanges(10 * 1024 * 1024, 4 * 1024 * 1024);
assert.strictEqual(ranges.length, 3, '10MB should split into 3 chunks');
assert.strictEqual(ranges[0].start, 0);
assert.strictEqual(ranges[0].end, 4 * 1024 * 1024);
assert.strictEqual(ranges[2].start, 8 * 1024 * 1024);
assert.strictEqual(ranges[2].end, 10 * 1024 * 1024);

// 2. Verify preflight warning rendering when AVX2 is missing
const html = app.renderTEIPreflightSummary({
  arch: 'amd64',
  cpu_cores: 8,
  available_mem_mb: 16384,
  has_avx2: false,
  has_avx512: false,
  docker_available: true,
  docker_version: '24.0.7',
  native_available: false,
  recommended_mode: 'docker',
  warnings: ['CPU 缺少 AVX2 指令集']
});
assert.ok(html.includes('⚠️ 无 AVX2'), 'should render missing AVX2 warning');
assert.ok(html.includes('CPU 缺少 AVX2 指令集'), 'should render warning details');

console.log('PASS: test_embedding_tei.js');
