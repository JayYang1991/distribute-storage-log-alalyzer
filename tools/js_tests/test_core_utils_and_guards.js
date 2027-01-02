const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const root = path.resolve(__dirname, '../..');
const modulesDir = path.join(root, 'internal/web/static/js/modules');

const coreJS = fs.readFileSync(path.join(modulesDir, 'core.js'), 'utf8');
const auditJS = fs.readFileSync(path.join(modulesDir, 'audit.js'), 'utf8');
const clusterJS = fs.readFileSync(path.join(modulesDir, 'cluster.js'), 'utf8');
const squadsJS = fs.readFileSync(path.join(modulesDir, 'squads.js'), 'utf8');
const multiAgentJS = fs.readFileSync(path.join(modulesDir, 'multi_agent.js'), 'utf8');

// 1. Structural de-duplication & single-source-of-truth guards.
assert.ok(!/^\s*formatDateTime\s*\(/m.test(auditJS), 'audit.js must not duplicate formatDateTime definition');
assert.ok(!/^\s*escapeHtml\s*\(/m.test(auditJS), 'audit.js must not duplicate escapeHtml definition');
assert.ok(!/^\s*async api\s*\(/m.test(clusterJS), 'cluster.js must not duplicate core app.api definition');
assert.ok(!/^\s*formatTaskDuration\s*\(/m.test(squadsJS), 'squads.js must not duplicate formatTaskDuration definition');
assert.ok(!/^\s*formatTaskDuration\s*\(/m.test(multiAgentJS), 'multi_agent.js must not duplicate formatTaskDuration definition');
assert.ok(/^\s*formatTaskDuration\s*\(/m.test(coreJS), 'core.js must define canonical formatTaskDuration');

// 2. Ensure fallback HTML escapers in multi_agent.js and squads.js escape quotes too.
assert.ok(
  !multiAgentJS.includes('replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")))'),
  'multi_agent.js fallback escapeHtml must escape quotes'
);
assert.ok(
  !squadsJS.includes('replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"));'),
  'squads.js fallback escapeHTML must escape quotes'
);

// 3. Behavioral verification of hoisted core utilities.
let capturedFetch = null;
const ctx = vm.createContext({
  window: {},
  document: {
    getElementById: () => null,
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener: () => {},
    body: { classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } }, appendChild() {} },
    documentElement: { setAttribute() {}, getAttribute() { return ''; }, style: { setProperty() {} } },
  },
  localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
  sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
  navigator: { clipboard: null },
  location: { pathname: '/', search: '', hash: '', origin: 'http://localhost' },
  history: { replaceState() {}, pushState() {} },
  fetch: async (url, init) => {
    capturedFetch = { url, init };
    return { ok: true, status: 200, async json() { return {}; } };
  },
  FormData: class FormData {},
  Date,
  URLSearchParams,
  console,
  setTimeout,
  clearTimeout,
});
ctx.window = ctx;
vm.runInContext(coreJS, ctx);
const app = ctx.window.app;

assert.equal(typeof app.escapeHtml, 'function', 'core.js must expose app.escapeHtml');
assert.equal(app.escapeHtml(0), '0', 'escapeHtml must preserve numeric 0');
assert.equal(app.escapeHtml(null), '', 'escapeHtml must map null to empty string');
assert.equal(app.escapeHtml(undefined), '', 'escapeHtml must map undefined to empty string');
assert.equal(app.escapeHtml(`<a href="x" title='y'>&`), '&lt;a href=&quot;x&quot; title=&#39;y&#39;&gt;&amp;');

assert.equal(typeof app.formatDateTime, 'function', 'core.js must expose app.formatDateTime');
assert.equal(app.formatDateTime(''), '-');
assert.match(app.formatDateTime('2026-06-01T08:09:10Z'), /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/);

(async () => {
  app.token = 'tok-123';
  app.shareToken = 'share-456';
  const callerHeaders = { 'X-Custom': 'yes' };
  await app.api('/api/test', 'POST', { hello: 'world' }, { headers: callerHeaders });

  assert.deepEqual(callerHeaders, { 'X-Custom': 'yes' }, 'app.api must not mutate caller options.headers');
  assert.equal(capturedFetch.url, '/api/test');
  assert.equal(capturedFetch.init.method, 'POST');
  assert.equal(capturedFetch.init.headers['X-Custom'], 'yes');
  assert.equal(capturedFetch.init.headers['Authorization'], 'Bearer tok-123');
  assert.equal(capturedFetch.init.headers['X-Share-Token'], 'share-456');
  assert.equal(capturedFetch.init.headers['Content-Type'], 'application/json');
  assert.equal(capturedFetch.init.body, '{"hello":"world"}');

  // 4. CSS syntax guard: ensure style.css has balanced braces (no unclosed/missing '{')
  // and that mode-events hides #single-ai-col-report properly.
  const styleCSS = fs.readFileSync(path.join(root, 'internal/web/static/css/style.css'), 'utf8');
  assert.ok(
    /\.single-ai-main-grid\.mode-events\s+#single-ai-col-report\s*\{/.test(styleCSS),
    'style.css must have opening brace on .single-ai-main-grid.mode-events #single-ai-col-report rule'
  );
  let braceDepth = 0;
  let minDepth = 0;
  let lineNo = 1;
  let firstNegativeLine = -1;
  let inComment = false;
  let quote = '';
  for (let i = 0; i < styleCSS.length; i++) {
    const ch = styleCSS[i];
    const next = styleCSS[i + 1];
    if (ch === '\n') lineNo++;
    if (inComment) {
      if (ch === '*' && next === '/') {
        inComment = false;
        i++;
      }
      continue;
    }
    if (quote) {
      if (ch === '\\') {
        if (next === '\n') lineNo++;
        i++;
      } else if (ch === quote) {
        quote = '';
      }
      continue;
    }
    if (ch === '/' && next === '*') {
      inComment = true;
      i++;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      continue;
    }
    if (ch === '{') {
      braceDepth++;
    } else if (ch === '}') {
      braceDepth--;
      if (braceDepth < minDepth) {
        minDepth = braceDepth;
        if (firstNegativeLine === -1) firstNegativeLine = lineNo;
      }
    }
  }
  assert.equal(inComment, false, 'style.css must not contain an unclosed comment');
  assert.equal(quote, '', 'style.css must not contain an unclosed string literal');
  assert.equal(minDepth, 0, `style.css brace depth went negative (${minDepth}) at line ${firstNegativeLine}`);
  assert.equal(braceDepth, 0, `style.css has unbalanced braces (final depth=${braceDepth})`);

  console.log('PASS: core utils hoisting, header immutability, quote-safe escaping, dedup guards, and CSS brace balance');
})().catch(err => {
  console.error(err);
  process.exit(1);
});
