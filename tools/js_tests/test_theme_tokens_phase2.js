const fs = require("fs");
const path = require("path");
const assert = require("assert");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");

// 1. index.html 不再残留硬编码深色表面色
const badHtmlMatches = html.match(/#0b0f19|#0f172a|#131c31|#1e293b|#0b1120|rgba\(15,\s*23,\s*42/gi) || [];
assert.strictEqual(badHtmlMatches.length, 0, `index.html still has hardcoded dark surfaces: ${badHtmlMatches.join(", ")}`);

// 2. style.css 在 token 定义区之外不再残留硬编码深色表面色
const cssAfterTokens = css.split("\n").slice(235).join("\n");
const badCssMatches = cssAfterTokens.match(/#0b0f19|#0f172a|#131c31|#1e293b|#0b1120/gi) || [];
assert.strictEqual(badCssMatches.length, 0, `style.css after tokens still has hardcoded dark surfaces: ${badCssMatches.join(", ")}`);

// 3. 日志查看器与高亮规则使用语义化变量
assert(css.includes("background: var(--bg-log-viewport)"), "file-viewer should use --bg-log-viewport");
assert(css.includes("color: var(--text-code)"), "v-line-text should use --text-code");
assert(css.includes("background: var(--match-bg)"), "mark.v-match should use --match-bg");
assert(css.includes("background-color: var(--log-error-bg)"), "v-level-error should use --log-error-bg");

console.log("✔ test_theme_tokens_phase2.js passed");
