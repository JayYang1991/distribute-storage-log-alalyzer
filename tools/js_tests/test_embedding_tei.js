const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const filePath = path.resolve(__dirname, '../../internal/web/static/js/modules/embedding_tei.js');
const code = fs.readFileSync(filePath, 'utf8');

const toasts = [];
let alertCalled = false;
const logsBox = { style: { display: 'none' }, textContent: '' };

const app = {
  escapeHtml(str) {
    return String(str || '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  },
  showToast(msg, type) {
    toasts.push({ msg, type });
  }
};

const sandbox = {
  window: { app },
  document: {
    getElementById(id) {
      return id === 'tei-logs-box' ? logsBox : null;
    }
  },
  navigator: {},
  fetch: async () => ({
    ok: true,
    json: async () => ({ base_url: 'http://127.0.0.1:8081/v1', model: 'bge-small-zh-v1.5', dimensions: 512 })
  }),
  alert: () => { alertCalled = true; },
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

// 3. Verify copyTEILogKBConfig falls back to #tei-logs-box without blocking alert when clipboard is unavailable
(async () => {
  await app.copyTEILogKBConfig('dep-1');
  assert.strictEqual(alertCalled, false, 'should not call blocking alert');
  assert.strictEqual(logsBox.style.display, 'block', 'should show #tei-logs-box fallback');
  assert.ok(logsBox.textContent.includes('"dimensions": 512'), 'should display logkb config JSON');
  assert.strictEqual(toasts[toasts.length - 1].type, 'info');
  console.log('PASS: test_embedding_tei.js');
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
