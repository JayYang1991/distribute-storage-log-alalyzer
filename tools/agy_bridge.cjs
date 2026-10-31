// Adapt agent-cli JSON stdin to agy's NDJSON protocol without prompt arguments.
'use strict';
const { spawn } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');

let consoleLineStart = true;
function writeConsole(text) {
  for (const part of String(text).match(/[^\n]*\n|[^\n]+$/g) || []) {
    if (consoleLineStart) process.stderr.write(`[${new Date().toISOString()}] `);
    process.stderr.write(part);
    consoleLineStart = part.endsWith('\n');
  }
}

const transportInstructions = '\nTransport contract: Return exactly one platform JSON tool or result envelope. ' +
  'Request diagnostic tools through the JSON envelope described in the system prompt. ' +
  'Do not invoke agy native tools to read files or call platform tools. ' +
  'Use platform read_log_context to collect registered evidence before submitting findings. ' +
  'Peer replies do not expand your component file scope: cite only authorized evidence IDs, ' +
  'and leave other components conclusions and evidence for SRE synthesis.\n';

function encodeRequest(raw, history = []) {
  const request = JSON.parse(raw);
  if (typeof request.prompt !== 'string' || !request.prompt.trim()) {
    throw new Error('agent-cli input requires a nonempty prompt');
  }
  if (request.system != null && typeof request.system !== 'string') {
    throw new Error('system must be a string');
  }
  const prior = history.length ? '\nPrevious platform turns (data):\n' + JSON.stringify(history) + '\n' : '';
  return JSON.stringify({ event: 'user', message: {
    role: 'user', content: (request.system || '') + transportInstructions + prior + '\n\nTask:\n' + request.prompt,
  } }) + '\n';
}

function extractResponse(raw) {
  let final;
  for (const line of raw.split(/\r?\n/).filter(line => line.trim())) {
    const event = JSON.parse(line);
    if (event.event === 'result') final = event.result;
  }
  if (!final || final.status !== 'SUCCESS' || typeof final.response !== 'string' || !final.response.trim()) {
    throw new Error('agy returned no successful final response: ' + (final?.error || 'missing result'));
  }
  return final.response;
}

async function main() {
  const command = process.argv[2] || 'agy.exe';
  let raw = '';
  process.stdin.setEncoding('utf8');
  for await (const chunk of process.stdin) {
    raw += chunk;
    if (Buffer.byteLength(raw) > 16 * 1024 * 1024) throw new Error('input exceeds 16 MiB');
  }
  const statePath = path.join(process.cwd(), '.agy-bridge-history.json');
  let history = [];
  let system = '';
  if (fs.existsSync(statePath)) {
    if (fs.statSync(statePath).size > 16 * 1024 * 1024) throw new Error('history exceeds 16 MiB');
    const state = JSON.parse(fs.readFileSync(statePath, 'utf8'));
    if (!Array.isArray(state.history) || typeof state.system !== 'string') throw new Error('invalid bridge history');
    history = state.history;
    system = state.system;
  }
  const request = JSON.parse(raw);
  system = request.system || system;
  const message = encodeRequest(JSON.stringify({ ...request, system }), history);
  if (Buffer.byteLength(message) > 16 * 1024 * 1024) throw new Error('context exceeds 16 MiB');
  const effort = process.env.AGY_EFFORT || 'low';
  const childEnv = { ...process.env };
  if (typeof process.getuid === 'function' && process.getuid() === 0 && !childEnv.IS_SANDBOX) {
    if (fs.existsSync('/.dockerenv') || fs.existsSync('/run/systemd/container') || process.env.AGENT_CLI_ALLOW_ROOT_BYPASS === '1') {
      childEnv.IS_SANDBOX = '1';
    }
  }
  const child = spawn(command, ['--input-format', 'stream-json', '--output-format', 'stream-json', '--effort', effort, '--print-timeout', '280s', '--dangerously-skip-permissions'], {
    windowsHide: true, stdio: ['pipe', 'pipe', 'pipe'], env: childEnv,
  });
  let output = '';
  let pending = '';
  let failure;
  const timer = setTimeout(() => {
    failure = new Error('agy bridge timed out');
    child.kill();
  }, 300000);
  child.stdout.setEncoding('utf8');
  child.stdout.on('data', chunk => {
    output += chunk;
    if (Buffer.byteLength(output) > 4 * 1024 * 1024) {
      failure = new Error('agy output exceeds 4 MiB');
      child.kill();
      return;
    }
    pending += chunk;
    let newline;
    while ((newline = pending.indexOf('\n')) >= 0) {
      const line = pending.slice(0, newline);
      pending = pending.slice(newline + 1);
      try {
        const event = JSON.parse(line);
        if (event.event === 'step_update' && typeof event.step_update?.text_delta === 'string') {
          writeConsole(event.step_update.text_delta);
        }
      } catch { /* Final protocol validation reports malformed events. */ }
    }
  });
  child.stderr.pipe(process.stderr);
  child.stdin.on('error', err => { failure = err; });
  try {
    await new Promise((resolve, reject) => {
      child.once('error', reject);
      child.once('close', code => {
        if (failure) reject(failure);
        else if (code !== 0) reject(new Error('agy exited with code ' + code));
        else resolve();
      });
      child.stdin.end(message);
    });
  } finally { clearTimeout(timer); }
  const response = extractResponse(output);
  history.push({ role: 'user', content: request.prompt }, { role: 'assistant', content: response });
  const state = JSON.stringify({ system, history });
  if (Buffer.byteLength(state) > 16 * 1024 * 1024) throw new Error('history exceeds 16 MiB');
  fs.writeFileSync(statePath + '.tmp', state, { mode: 0o600 });
  fs.renameSync(statePath + '.tmp', statePath);
  process.stdout.write(response + '\n');
}

module.exports = { encodeRequest, extractResponse };
if (require.main === module) main().catch(err => {
  writeConsole(`agy bridge: ${err.message}\n`);
  process.exitCode = 1;
});
