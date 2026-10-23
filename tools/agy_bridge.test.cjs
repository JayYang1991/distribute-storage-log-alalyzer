'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { encodeRequest, extractResponse } = require('./agy_bridge.cjs');

test('large Unicode prompts remain one NDJSON message with the complete system role', () => {
  const prompt = '磁盘 I/O error\n"request"\\path '.repeat(3000);
  const message = encodeRequest(JSON.stringify({ system: '诊断协议', prompt }));
  assert.equal(message.trim().split('\n').length, 1);
  const decoded = JSON.parse(message);
  assert.equal(decoded.event, 'user');
  assert.equal(decoded.message.role, 'user');
  assert.ok(decoded.message.content.startsWith('诊断协议\nTransport contract:'));
  assert.ok(decoded.message.content.endsWith('\n\nTask:\n' + prompt));
});

test('later turns replay prior tool requests and tool evidence', () => {
  const history = [{ role: 'assistant', content: '{"tool":{"name":"read_log_context"}}' },
    { role: 'user', content: 'evidence ev-123: media_error' }];
  const message = JSON.parse(encodeRequest('{"prompt":"continue","system":"role"}', history));
  assert.ok(message.message.content.includes(JSON.stringify(history)));
  assert.ok(message.message.content.endsWith('Task:\ncontinue'));
});

test('invalid requests fail before invoking agy', () => {
  for (const raw of ['{}', '{"prompt":" "}', '{"prompt":4}', '{"prompt":"ok","system":{}}', '{}{}']) {
    assert.throws(() => encodeRequest(raw));
  }
});

test('extract only the final response from agy lifecycle and streaming events', () => {
  const response = '{"tool":{"name":"read_log_context","file":"storage/osd.log"}}';
  const raw = [
    { event: 'init', conversation_id: 'example' },
    { event: 'step_update', step_update: { text_delta: 'partial JSON' } },
    { event: 'result', result: { status: 'SUCCESS', response } },
  ].map(item => JSON.stringify(item)).join('\r\n');
  assert.equal(extractResponse(raw), response);
});

test('missing, malformed, empty and failed responses cannot masquerade as diagnosis', () => {
  for (const raw of ['', 'invalid', '{"event":"init"}',
    '{"event":"result","result":{"status":"ERROR","response":"wrong","error":"auth failed"}}',
    '{"event":"result","result":{"status":"SUCCESS","response":""}}']) {
    assert.throws(() => extractResponse(raw));
  }
});
