require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // 1. 验证分享横幅与日志查看器内包含免登录查看与下载入口
  assert.ok(html.includes('id="share-view-banner"'), 'share-view-banner must exist');
  assert.ok(html.includes('app.viewSharedArchive()'), 'share-view-banner must expose viewSharedArchive button');
  assert.ok(html.includes('app.downloadSharedArchive()'), 'share-view-banner must expose downloadSharedArchive button');
  assert.ok(html.includes('id="btn-download-full-archive"'), 'btn-download-full-archive must exist');
  assert.ok(html.includes('app.downloadCurrentArchive()'), 'modal must call app.downloadCurrentArchive()');

  const viewerCode = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/viewer.js'), 'utf8');
  const coreCode = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/core.js'), 'utf8');
  const archivesCode = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/archives.js'), 'utf8');

  const clickedLinks = [];
  const openedModals = [];
  const removedStorageKeys = [];
  const viewedArgs = [];

  const domElements = new Map();
  function getOrCreateElement(id) {
    if (!domElements.has(id)) {
      domElements.set(id, {
        id,
        value: '',
        innerText: '',
        innerHTML: '',
        style: {},
        classList: {
          add() {},
          remove() {},
          contains() { return false; },
          toggle() {}
        }
      });
    }
    return domElements.get(id);
  }

  const app = {
    token: '',
    shareToken: 'sh_guest_123',
    shareInfo: null,
    currentUser: null,
    archives: [],
    currentViewingArchiveID: 'arc_shared_1',
    currentViewingFile: { archiveID: 'arc_shared_1', relPath: 'node1/osd.log' },
    escape(str) {
      return String(str || '').replace(/[&<>"']/g, s => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[s]));
    },
    openModal(id) {
      openedModals.push(id);
    },
    closeModal() {},
    updateUserUI() {},
    refreshData() {},
    doLogout() {
      this.token = '';
      this.openModal('modal-login');
    },
    async api(url) {
      if (url === '/api/auth/me') {
        return { ok: false, status: 401, text: async () => '登录会话已过期' };
      }
      return { ok: false, status: 404, text: async () => 'not found' };
    }
  };

  const sandbox = {
    app,
    window: {
      app,
      addEventListener() {},
      location: {
        origin: 'http://127.0.0.1:8080',
        pathname: '/',
        search: '?archive_id=arc_shared_1&share=sh_guest_123'
      }
    },
    document: {
      getElementById: (id) => getOrCreateElement(id),
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener() {},
      createElement: (tag) => {
        if (tag === 'a') {
          return {
            href: '',
            download: '',
            click() {
              clickedLinks.push({ href: this.href, download: this.download });
            }
          };
        }
        return getOrCreateElement(tag);
      },
      body: {
        appendChild() {},
        removeChild() {}
      }
    },
    localStorage: {
      getItem: () => null,
      setItem() {},
      removeItem(k) { removedStorageKeys.push(k); }
    },
    sessionStorage: {},
    URLSearchParams,
    fetch: async (url) => {
      if (url === '/api/shares/sh_guest_123') {
        return {
          ok: true,
          json: async () => ({
            share_id: 'sh_guest_123',
            archive_id: 'arc_shared_1',
            file_path: 'node1/osd.log',
            archive: { id: 'arc_shared_1', filename: 'cluster.tar.gz', category: 'Ceph' }
          })
        };
      }
      return { ok: false, status: 404, text: async () => 'not found' };
    },
    console,
    setTimeout,
    clearTimeout,
    JSON
  };
  sandbox.window.document = sandbox.document;
  vm.createContext(sandbox);
  vm.runInContext(coreCode, sandbox);
  vm.runInContext(viewerCode, sandbox);
  vm.runInContext(archivesCode, sandbox);

  const liveApp = sandbox.window.app;
  Object.assign(liveApp, {
    token: '',
    shareToken: 'sh_guest_123',
    shareInfo: null,
    currentUser: null,
    archives: [],
    currentViewingArchiveID: 'arc_shared_1',
    currentViewingFile: { archiveID: 'arc_shared_1', relPath: 'node1/osd.log' },
    openModal(id) {
      openedModals.push(id);
    },
    closeModal() {},
    updateUserUI() {},
    refreshData() {},
    doLogout() {
      this.token = '';
      this.openModal('modal-login');
    },
    async api(url) {
      if (url === '/api/auth/me') {
        return { ok: false, status: 401, text: async () => '登录会话已过期' };
      }
      return { ok: false, status: 404, text: async () => 'not found' };
    }
  });

  // 2. 验证未登录访客点击“下载原压缩包”与“下载此文件”携带 share 参数，无需登录
  liveApp.token = '';
  liveApp.shareToken = 'sh_guest_123';
  liveApp.downloadCurrentArchive();
  liveApp.downloadCurrentViewingFile();

  assert.equal(clickedLinks.length, 2, 'should trigger 2 download links');
  assert.equal(
    clickedLinks[0].href,
    '/api/archives/arc_shared_1/download?share=sh_guest_123',
    'downloadArchive without login must include share query param'
  );
  assert.equal(
    clickedLinks[1].href,
    '/api/archives/arc_shared_1/download-file?path=node1%2Fosd.log&share=sh_guest_123',
    'downloadFile without login must include share query param'
  );

  // 3. 验证携带过期 token 打开分享链接时，静默清理过期 token 且不弹出登录框，直接进入日志查看
  liveApp.token = 'expired_token_999';
  liveApp.shareToken = null;
  liveApp.viewFiles = async (archiveID, targetFile) => {
    viewedArgs.push({ archiveID, targetFile });
  };
  await liveApp.checkShareLinkOnStartup();

  assert.equal(liveApp.token, '', 'expired token must be cleared in share mode');
  assert.ok(removedStorageKeys.includes('token'), 'expired token must be removed from localStorage');
  assert.ok(!openedModals.includes('modal-login'), 'must NOT open login modal when opening share link');
  assert.deepEqual(viewedArgs, [{ archiveID: 'arc_shared_1', targetFile: 'node1/osd.log' }]);

  // 4. 验证从分享横幅点击查看日志与下载原压缩包
  clickedLinks.length = 0;
  viewedArgs.length = 0;
  liveApp.viewSharedArchive();
  liveApp.downloadSharedArchive();
  assert.deepEqual(viewedArgs, [{ archiveID: 'arc_shared_1', targetFile: 'node1/osd.log' }]);
  assert.equal(clickedLinks[0].href, '/api/archives/arc_shared_1/download?share=sh_guest_123');

  console.log('✔ test_share_guest_view_and_download.js passed');
}

run().catch((err) => {
  console.error(err);
  process.exit(1);
});
