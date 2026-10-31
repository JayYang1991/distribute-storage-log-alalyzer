require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const cssPath = path.join(__dirname, '../../internal/web/static/css/style.css');
  const css = fs.readFileSync(cssPath, 'utf8');

  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // ========================================================
  // 1. CSS 静态规则验证 (防 Flexbox 溢出截断与滚动条看护)
  // ========================================================
  assert.ok(css.includes('.modal-overlay'), 'style.css must have .modal-overlay');
  assert.ok(css.includes('overflow-y: auto;'), 'style.css must enable modal overlay scrolling');
  
  // .modal-body 必须具备 min-height: 0 与 flex: 1 1 auto，且配置滚动条
  const modalBodyMatch = css.match(/\.modal-body\s*\{([^}]+)\}/);
  assert.ok(modalBodyMatch, 'style.css must define .modal-body');
  const modalBodyRules = modalBodyMatch[1];
  assert.ok(modalBodyRules.includes('min-height: 0;'), '.modal-body must have min-height: 0 to break flexbox content expansion');
  assert.ok(modalBodyRules.includes('flex: 1 1 auto;'), '.modal-body must have flex: 1 1 auto');
  assert.ok(modalBodyRules.includes('overflow-y: auto;'), '.modal-body must have overflow-y: auto');
  assert.ok(modalBodyRules.includes('scrollbar-width: thin;'), '.modal-body must define scrollbar-width');
  assert.ok(css.includes('.modal-body::-webkit-scrollbar'), '.modal-body must have webkit scrollbar rules');

  // ========================================================
  // 2. HTML 结构与自适应布局属性看护
  // ========================================================
  // (1) 智能诊断中心模态框标题栏：防缩放下挤压截断
  assert.ok(html.includes('id="modal-diagnosis"'), 'modal-diagnosis must exist');
  assert.ok(html.includes('id="btn-diag-client-download"'), 'btn-diag-client-download button must exist');
  
  // 校验诊断中心标题栏具备 flex-wrap 与 margin-left: auto
  const diagHeaderIdx = html.indexOf('id="diag-modal-title"');
  assert.ok(diagHeaderIdx > 0, 'diag-modal-title must exist');
  const diagHeaderSection = html.slice(diagHeaderIdx - 200, diagHeaderIdx + 800);
  assert.ok(diagHeaderSection.includes('flex-wrap: wrap;'), 'diagnosis modal-header must allow flex-wrap on title/tabs');
  assert.ok(diagHeaderSection.includes('margin-left: auto;'), 'action buttons in diagnosis header must use margin-left: auto');

  // (2) 客户端下载窗口：折叠指南与滚动保护
  assert.ok(html.includes('id="modal-agent-cli-download"'), 'modal-agent-cli-download must exist');
  assert.ok(html.includes('id="agent-cli-guide-details"'), 'agent-cli-guide-details details tag must exist');
  assert.ok(html.includes('id="agent-cli-packages-grid"'), 'agent-cli-packages-grid must exist');
  assert.ok(html.includes('id="agent-cli-header-upload-btn"'), 'agent-cli-header-upload-btn must exist');

  const downloadModalIdx = html.indexOf('id="modal-agent-cli-download"');
  const nextModalIdx = html.indexOf('id="modal-diagnosis-preflight"');
  const downloadModalSection = html.slice(downloadModalIdx, nextModalIdx > downloadModalIdx ? nextModalIdx : downloadModalIdx + 10000);
  assert.ok(downloadModalSection.includes('min-height: 0;'), 'download modal-body must have min-height: 0');
  assert.ok(downloadModalSection.includes('flex: 1 1 auto;'), 'download modal-body must have flex: 1 1 auto');
  assert.ok(downloadModalSection.includes('overflow-y: auto;'), 'download modal-body must have overflow-y: auto');
  assert.ok(downloadModalSection.includes('<details class="card" id="agent-cli-guide-details"'), 'operation guide must be encapsulated in details element');
  assert.ok(downloadModalSection.includes('环境变量配置与 Linux root 权限提示'), 'download guide must contain environment variable and Linux root guidance');
  assert.ok(downloadModalSection.includes('IS_SANDBOX'), 'download guide must explain IS_SANDBOX resolution for root/sudo permission errors');

  // ========================================================
  // 3. 前端行为逻辑与权限隔离模拟 (VM 执行)
  // ========================================================
  const multiAgentJsPath = path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js');
  const multiAgentJs = fs.readFileSync(multiAgentJsPath, 'utf8');

  const samplePackages = [
    {
      os: 'linux',
      arch: 'amd64',
      target: 'linux-amd64',
      platform_name: 'Linux (x86_64)',
      filename: 'agent-cli-linux-amd64.tar.gz',
      available: false,
      size_human: '0 B'
    },
    {
      os: 'linux',
      arch: 'arm64',
      target: 'linux-arm64',
      platform_name: 'Linux (ARM64)',
      filename: 'agent-cli-linux-arm64.tar.gz',
      available: false,
      size_human: '0 B'
    },
    {
      os: 'windows',
      arch: 'amd64',
      target: 'windows-amd64',
      platform_name: 'Windows (x86_64)',
      filename: 'agent-cli-windows-amd64.zip',
      available: true,
      size_human: '18.5 MB'
    },
    {
      os: 'windows',
      arch: 'arm64',
      target: 'windows-arm64',
      platform_name: 'Windows (ARM64)',
      filename: 'agent-cli-windows-arm64.zip',
      available: false,
      size_human: '0 B'
    }
  ];

  function createMockDOM(ua, currentUser) {
    const elements = new Map();

    function makeElement(tag, id = '') {
      const el = {
        tagName: tag.toUpperCase(),
        id,
        hidden: false,
        disabled: false,
        style: {},
        className: '',
        textContent: '',
        innerHTML: '',
        children: [],
        replaceChildren() {
          this.children = [];
          this.innerHTML = '';
        },
        appendChild(child) {
          this.children.push(child);
          return child;
        },
        append(...items) {
          for (const it of items) {
            if (typeof it === 'string') {
              this.textContent += it;
            } else if (it) {
              this.children.push(it);
            }
          }
        }
      };
      return el;
    }

    const grid = makeElement('div', 'agent-cli-packages-grid');
    const pathEl = makeElement('span', 'agent-cli-server-path');
    const headerUploadBtn = makeElement('button', 'agent-cli-header-upload-btn');

    elements.set('agent-cli-packages-grid', grid);
    elements.set('agent-cli-server-path', pathEl);
    elements.set('agent-cli-header-upload-btn', headerUploadBtn);

    const documentMock = {
      createElement(tag) {
        return makeElement(tag);
      },
      getElementById(id) {
        return elements.get(id) || null;
      }
    };

    const windowMock = {
      app: {
        currentUser,
        token: 'test-token',
        api: async (url) => {
          if (url === '/api/diagnosis/client-packages') {
            return {
              ok: true,
              json: async () => ({
                packages_dir: './data/packages/agent-cli/',
                items: JSON.parse(JSON.stringify(samplePackages))
              })
            };
          }
          return { ok: false, text: async () => 'Not found' };
        },
        escape: (s) => String(s || ''),
        triggerAgentCliPackageUpload: () => {}
      }
    };

    const navigatorMock = {
      userAgent: ua,
      platform: ua.includes('Windows') ? 'Win32' : 'Linux x86_64'
    };

    return { elements, windowMock, documentMock, navigatorMock };
  }

  // 场景 A: Windows 普通操作员 (非管理员) 访问
  {
    const mock = createMockDOM('Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36', { role: 'operator' });
    const ctx = vm.createContext({
      window: mock.windowMock,
      document: mock.documentMock,
      navigator: mock.navigatorMock,
      console,
      el: (id) => mock.documentMock.getElementById(id)
    });

    vm.runInContext(multiAgentJs, ctx);
    await mock.windowMock.app.loadAgentCliPackagesList();

    const headerUpload = mock.documentMock.getElementById('agent-cli-header-upload-btn');
    assert.equal(headerUpload.hidden, true, 'Header upload button must be hidden for non-admin accounts');

    const grid = mock.documentMock.getElementById('agent-cli-packages-grid');
    assert.equal(grid.children.length, 4, 'Must render 4 packages');

    // 验证置顶项是否为 Windows (智能系统探测与排序)
    const firstCard = grid.children[0];
    const firstCardText = JSON.stringify(firstCard);
    assert.ok(firstCardText.includes('Windows'), 'First package card must be Windows for Windows client');
    assert.ok(firstCardText.includes('推荐当前系统'), 'First card must have recommendation badge');

    // 验证所有卡片都有“下载安装包”按钮，绝不允许用上传按钮替代！
    let foundActiveDl = 0;
    let foundDisabledDl = 0;
    let foundAdminUpload = 0;

    for (const card of grid.children) {
      const cardStr = JSON.stringify(card);
      if (cardStr.includes('下载安装包') && !cardStr.includes('未就绪')) {
        foundActiveDl++;
      }
      if (cardStr.includes('下载安装包 (未就绪)')) {
        foundDisabledDl++;
      }
      if (cardStr.includes('管理员上传该包')) {
        foundAdminUpload++;
      }
    }

    assert.equal(foundActiveDl, 1, 'Should have 1 active download button (windows-amd64 was available: true)');
    assert.equal(foundDisabledDl, 3, 'Should have 3 disabled download buttons for unready packages');
    assert.equal(foundAdminUpload, 0, 'Non-admin user must NOT see any package upload buttons');
  }

  // 场景 B: Linux 管理员访问
  {
    const mock = createMockDOM('Mozilla/5.0 (X11; Linux x86_64)', { role: 'admin' });
    const ctx = vm.createContext({
      window: mock.windowMock,
      document: mock.documentMock,
      navigator: mock.navigatorMock,
      console,
      el: (id) => mock.documentMock.getElementById(id)
    });

    vm.runInContext(multiAgentJs, ctx);
    await mock.windowMock.app.loadAgentCliPackagesList();

    const headerUpload = mock.documentMock.getElementById('agent-cli-header-upload-btn');
    assert.equal(headerUpload.hidden, false, 'Header upload button must be visible for admin accounts');

    const grid = mock.documentMock.getElementById('agent-cli-packages-grid');
    // 验证置顶项是否为 Linux
    const firstCard = grid.children[0];
    const firstCardText = JSON.stringify(firstCard);
    assert.ok(firstCardText.includes('Linux'), 'First package card must be Linux for Linux client');
    assert.ok(firstCardText.includes('推荐当前系统'), 'First card must have recommendation badge');

    let foundAdminUpload = 0;
    for (const card of grid.children) {
      const cardStr = JSON.stringify(card);
      if (cardStr.includes('管理员上传该包')) {
        foundAdminUpload++;
      }
    }
    assert.equal(foundAdminUpload, 3, 'Admin user should see upload buttons for unready packages');
  }

  console.log('✔ test_modal_scroll_and_download_responsive.js passed all assertions!');
}

run().catch((err) => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
