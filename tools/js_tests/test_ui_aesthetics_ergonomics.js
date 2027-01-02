const fs = require("fs");
const path = require("path");
const assert = require("assert");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");

// 1. All 4 themes define semantic tokens introduced in UI polish.
for (const theme of ['[data-theme="dark"]', '[data-theme="light"]', '[data-theme="warm"]', '[data-theme="oled"]']) {
  const start = css.indexOf(theme);
  assert(start >= 0, `missing theme block ${theme}`);
  const end = css.indexOf("}", start);
  const block = css.slice(start, end);
  for (const tok of [
    "--text-secondary:",
    "--primary-soft:",
    "--primary-border:",
    "--focus-ring:",
    "--shadow-card:",
    "--shadow-card-hover:",
    "--shadow-modal:",
    "--shadow-topbar:",
    "--card-top-highlight:"
  ]) {
    assert(block.includes(tok), `${theme} must define ${tok}`);
  }
}

// 2. Shell, brand, and top-bar cleanliness.
assert(html.includes('href="/css/style.css?v=20270102-ui-polish"'), "index.html should bump style.css cache-buster");
assert(!html.includes('id="app-brand-version" onclick="event.stopPropagation(); app.openAboutModal();" title="点击查看系统版本与构建信息" style='), "brand-version should not carry inline purple styles");
assert(css.includes(".brand-version {"), "style.css must define .brand-version");
assert(!css.includes("-webkit-text-fill-color: transparent;\n}"), "brand-title should not use transparent gradient fill");
assert(html.includes('id="alarm-top-indicator" class="top-status-pill"'), "#alarm-top-indicator must use .top-status-pill");
assert(html.includes('id="ha-top-indicator" class="top-status-pill"'), "#ha-top-indicator must use .top-status-pill");
assert(css.includes(".top-status-pill {"), "style.css must define .top-status-pill");

// 3. Sticky top-bar & jitter-free active nav indicator.
const topBarStart = css.indexOf(".top-bar {");
const topBarBlock = css.slice(topBarStart, css.indexOf("}", topBarStart));
assert(topBarBlock.includes("position: sticky;"), ".top-bar must be sticky");
assert(topBarBlock.includes("box-shadow: var(--shadow-topbar);"), ".top-bar must use --shadow-topbar");
assert(css.includes(".nav-item.active::before"), "active nav item must use ::before indicator bar instead of border-left shift");

// 4. Collapsed sidebar hides theme switcher and logs error badge.
const collapsedStart = css.indexOf(".sidebar.collapsed .brand-text,");
const collapsedBlock = css.slice(collapsedStart, css.indexOf("}", collapsedStart));
assert(collapsedBlock.includes(".theme-switcher-row"), "collapsed sidebar must hide .theme-switcher-row");
assert(collapsedBlock.includes("#nav-logs-error-badge"), "collapsed sidebar must hide #nav-logs-error-badge");

// 5. Buttons, tabular numerals, tables, forms, and modals.
const btnPrimaryStart = css.indexOf(".btn-primary {");
const btnPrimaryBlock = css.slice(btnPrimaryStart, css.indexOf("}", btnPrimaryStart));
assert(btnPrimaryBlock.includes("color: var(--text-inverse);"), ".btn-primary must use --text-inverse");
assert(css.includes(".btn:disabled,"), "style.css must style disabled buttons");
assert(css.includes("font-variant-numeric: tabular-nums;"), "metrics/tables/badges should use tabular-nums");

const thStart = css.indexOf("thead th {");
assert(thStart >= 0, "style.css must define sticky thead th");
const thBlock = css.slice(thStart, css.indexOf("}", thStart));
assert(thBlock.includes("position: sticky;"), "thead th must be sticky");
assert(!thBlock.includes("text-transform: uppercase;"), "thead th should preserve exact case for technical identifiers");

assert(css.includes("box-shadow: 0 0 0 3px var(--focus-ring);"), "form controls must use crisp focus ring");
assert(css.includes(".modal-overlay.active .modal-content"), "modal should animate smoothly when activated");

// 6. Accessibility: global focus-visible ring & reduced motion.
assert(css.includes("outline: 2px solid var(--primary);"), "global :focus-visible outline must be defined");
assert(css.includes("@media (prefers-reduced-motion: reduce)"), "must respect prefers-reduced-motion");

console.log("✔ test_ui_aesthetics_ergonomics.js passed");
