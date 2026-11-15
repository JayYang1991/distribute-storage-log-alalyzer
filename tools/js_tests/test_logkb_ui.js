const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const logkbPath = path.resolve(__dirname, '../../internal/web/static/js/modules/logkb.js');
const indexPath = path.resolve(__dirname, '../../internal/web/static/index.html');
const logkbCode = fs.readFileSync(logkbPath, 'utf8');
const indexHtml = fs.readFileSync(indexPath, 'utf8');

// Verify index.html wiring and non-shrinking pretriage card layout
['modal-logkb', 'btn-sidebar-logkb', 'ma-squad-task-logkb-pretriage', 'ma-squad-logkb-pretriage-card', '/js/modules/logkb.js'].forEach((id) => {
  assert(indexHtml.includes(id), `index.html missing required LogKB UI element: ${id}`);
});
assert(indexHtml.includes('id="ma-squad-logkb-pretriage-card"') && indexHtml.includes('flex-shrink: 0; overflow: visible;'), 'ma-squad-logkb-pretriage-card must set flex-shrink: 0 and overflow: visible to prevent flex clipping');

const elements = {
  'logkb-bundle-list': { innerHTML: '' },
  'logkb-upload-components': { value: '' },
  'logkb-edit-comps-kb-1': { value: 'osd, bluestore' },
  'logkb-search-query': { value: 'osd 12 heartbeat timeout' },
  'logkb-search-component': { value: 'osd' },
  'logkb-search-results': { innerHTML: '' },
  'ma-squad-logkb-pretriage-card': { hidden: true },
  'ma-squad-logkb-pretriage-body': { innerHTML: '' },
  'logkb-component-chips': { innerHTML: '' }
};

const fetchCalls = [];
const notifications = [];

const app = {
  multiAgentConfig: { bindings: [{ component: 'bluestore' }] },
  openModal() {},
  showNotification(msg, type) { notifications.push({ msg, type }); },
  escapeHtml(str) {
    return String(str || '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  }
};

const sandbox = {
  window: { app },
  document: {
    getElementById(id) {
      return elements[id] || null;
    }
  },
  fetch: async (url, opts = {}) => {
    fetchCalls.push({ url, opts });
    if (url === '/api/logkb/bundles' && (!opts.method || opts.method === 'GET')) {
      return {
        ok: true,
        json: async () => ({
          bundles: [{
            id: 'kb-1',
            name: 'OSD KB',
            components: ['osd'],
            card_count: 12,
            point_count: 12,
            dimensions: 512,
            enabled: true
          }]
        })
      };
    }
    if (url === '/api/logkb/bundles/kb-1' && opts.method === 'PUT') {
      return { ok: true, json: async () => ({ id: 'kb-1', components: ['osd', 'bluestore'] }) };
    }
    if (url === '/api/logkb/search' && opts.method === 'POST') {
      return {
        ok: true,
        json: async () => ({
          scope_candidates: [{ component: 'osd', confidence_score: 0.91 }],
          hits: [{
            card_id: 'c-osd-1',
            components: ['osd'],
            score: 0.91,
            matched_by: ['template_regex', 'lexical'],
            raw_format: 'osd %d heartbeat timeout',
            direct_trigger: 'OSD heartbeat timed out',
            candidate_causes: ['Network jitter']
          }]
        })
      };
    }
    return { ok: true, json: async () => ({}) };
  },
  console
};

vm.runInNewContext(logkbCode, sandbox);

(async () => {
  app.appendLogKBComponent('osd');
  app.appendLogKBComponent('OSD');
  assert.strictEqual(elements['logkb-upload-components'].value, 'osd');

  await app.loadLogKBBundles();
  assert(elements['logkb-bundle-list'].innerHTML.includes('OSD KB'));
  assert(elements['logkb-bundle-list'].innerHTML.includes('osd'));

  await app.saveLogKBBundleComponents('kb-1');
  const putCall = fetchCalls.find((c) => c.url === '/api/logkb/bundles/kb-1' && c.opts.method === 'PUT');
  assert(putCall, 'expected PUT /api/logkb/bundles/kb-1 call');
  assert.deepStrictEqual(JSON.parse(putCall.opts.body), { components: ['osd', 'bluestore'] });

  await app.searchLogKBPreview();
  assert(elements['logkb-search-results'].innerHTML.includes('c-osd-1'));
  assert(elements['logkb-search-results'].innerHTML.includes('template_regex'));

  app.renderSquadLogKBPreTriage({
    kind: 'squad',
    logkb_pre_triage: [{
      component: 'osd',
      bundle_name: 'OSD KB',
      confidence_score: 0.91,
      matched_cards: ['c-osd-1'],
      top_triggers: ['OSD heartbeat timed out'],
      candidate_causes: ['Network jitter'],
      verify_steps: ['Check ping']
    }]
  });
  assert.strictEqual(elements['ma-squad-logkb-pretriage-card'].hidden, false);
  assert(elements['ma-squad-logkb-pretriage-body'].innerHTML.includes('OSD heartbeat timed out'));

  app.renderSquadLogKBPreTriage({ kind: 'squad', logkb_pre_triage: [] });
  assert.strictEqual(elements['ma-squad-logkb-pretriage-card'].hidden, true);

  console.log('test_logkb_ui.js passed!');
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
