#!/usr/bin/env node
// Real Chrome guard: production page + real HTTP + JSON + canvas/flamegraph.
// Resolve Playwright from NODE_PATH or an existing project installation.
const fs = require('node:fs');
const os = require('node:os');
const { chromium } = require('playwright');

async function main() {
  const args = process.argv.slice(2);
  const option = (key, fallback) => {
    const i = args.indexOf(key);
    return i < 0 ? fallback : args[i + 1];
  };
  const url = option('--url', 'http://127.0.0.1:18089/benchmark');
  const sizes = option('--sizes', '512,1024').split(',').map(Number);
  const enginesResponse = await fetch(new URL('/benchmark/engines', url));
  if (!enginesResponse.ok) throw new Error('Unable to verify built-in engine coverage');
  const engineList = option('--engines', (await enginesResponse.json()).join(',')).split(',');
  const reportPath = option('--report', '/tmp/chart-browser-report.json');
  if (!sizes.length || sizes.some(size => !Number.isInteger(size) || size < 512 || size > 4096)) {
    throw new Error('Every browser SLO input must be between 512 and 4096 MiB');
  }
  const chromePath = process.env.CHROME_BIN || '/usr/bin/google-chrome';
  const browser = await chromium.launch({headless: true, ...(fs.existsSync(chromePath) ? {executablePath: chromePath} : {})});
  const report = {timestamp: new Date().toISOString(), browser: browser.version(), viewport: {width: 1440, height: 1000},
    cpu: os.cpus()[0]?.model, cpus: os.cpus().length, slo_ms: 1000,
    scope: 'Cold application cache, local loopback ChartEngine HTTP and production UI to two animation frames after draw. Excludes generation, Manager proxy/auth, remote storage/network and OS cache eviction.', results: []};
  let failed = false;
  try {
    const page = await browser.newPage({viewport: report.viewport, deviceScaleFactor: 1});
    page.on('dialog', async dialog => { await dialog.dismiss(); });
    await page.goto(url);
    await page.waitForFunction(() => typeof window.runChartBenchmark === 'function');
    for (const size of sizes) {
      for (const engine of engineList) {
        for (const variant of engine === 'perf' ? ['folded', 'script'] : ['folded']) {
          let result;
          try {
            result = await page.evaluate(async ({engine, size, variant}) => window.runChartBenchmark(engine, size, variant), {engine, size, variant});
            if (!Number.isFinite(result.total_ms) || result.total_ms <= 0 || result.bytes < size * 1024 * 1024 || !result.correctness_passed || result.errors.length || (!result.points && !result.flame_samples)) {
              result.status = 'INVALID';
            } else { result.status = result.total_ms <= 1000 ? 'PASS' : 'FAIL_SLO'; }
          } catch (error) {
            result = {engine, size_mib: size, variant, status: 'ERROR', error: String(error)};
          }
          if (result.status !== 'PASS') failed = true;
          report.results.push(result);
          fs.writeFileSync(reportPath, JSON.stringify(report, null, 2) + '\n');
          console.log(JSON.stringify(result));
        }
      }
    }
    await page.screenshot({path: reportPath.replace(/\.json$/, '') + '.png', fullPage: true});
  } finally {
    await browser.close();
  }
  process.exitCode = failed ? 1 : 0;
}
main().catch(error => { console.error(`[${new Date().toISOString()}]`, error); process.exitCode = 1; });
