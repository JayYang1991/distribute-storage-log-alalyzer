const fs = require("fs");
const path = require("path");
const assert = require("assert");

const rootDir = path.resolve(__dirname, "..", "..");
const chartsSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/charts.js"), "utf8");
const coreSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/core.js"), "utf8");

assert(chartsSrc.includes("var(--primary)") && chartsSrc.includes("var(--text-main)"), "charts.js series selector should use theme CSS variables");
assert(chartsSrc.includes("this.getThemeTokens"), "charts.js drawBaseChart should read dynamic theme tokens");
assert(chartsSrc.includes('addEventListener("app:themechange"'), "charts.js should redraw on app:themechange");
assert(coreSrc.includes("getThemeTokens()"), "core.js should expose getThemeTokens()");

console.log("✔ test_theme_charts_phase3.js passed");
