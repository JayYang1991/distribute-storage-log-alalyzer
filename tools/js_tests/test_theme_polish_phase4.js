const fs = require("fs");
const path = require("path");
const assert = require("assert");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");
const coreSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/core.js"), "utf8");
const chartsSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/charts.js"), "utf8");
const archivesSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/archives.js"), "utf8");

// 1. 滚动条与图表网格语义变量检查
assert(css.includes("--scrollbar-thumb:") && css.includes("--chart-grid:") && css.includes("--chart-axis:"), "CSS should define scrollbar and chart grid/axis tokens");
assert(css.includes("var(--scrollbar-thumb)"), "CSS scrollbars should use var(--scrollbar-thumb)");

// 2. 主题色板预览胶囊检查
assert(html.includes('data-theme-swatch="dark"') && html.includes('data-theme-swatch="light"'), "index.html should render theme swatch buttons");
assert(css.includes(".theme-swatch-btn"), "CSS should define .theme-swatch-btn");

// 3. Markdown 与动态 JS 模板去硬编码检查
assert(!coreSrc.includes('<h3 style="color:#f8fafc'), "renderMarkdown h3 should use var(--text-main)");
assert(!archivesSrc.includes("background: #080c14"), "archives.js should not hardcode #080c14");
assert(coreSrc.includes("gridLine:") && coreSrc.includes("axisLine:"), "getThemeTokens() should expose gridLine and axisLine");
assert(chartsSrc.includes("hmAxisTheme.gridLine") && chartsSrc.includes("hmAxisTheme.axisLine"), "charts.js should use theme gridLine and axisLine");

console.log("✔ test_theme_polish_phase4.js passed");
