/*
 * Copyright 2025-2026 Nuvolaris Inc
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published
 * by the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

// The views' bridge (main/mcpview-bridge.js): once the public gateway answers
// that the account was removed, the whole view says so (issue #373).
// Run: node --test tests/view-bridge.test.mjs

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const script = readFileSync(new URL('../main/mcpview-bridge.js', import.meta.url), 'utf8');

function load() {
  const listeners = []; const body = [];
  const el = () => ({ children: [], style: {}, setAttribute() {}, appendChild(c) { this.children.push(c); } });
  const document = {
    documentElement: { getAttribute: () => 'dark', setAttribute() {}, scrollWidth: 1, scrollHeight: 1 },
    body: { children: body, appendChild: (c) => body.push(c) },
    createElement: el,
    getElementById: (id) => body.find((c) => c.id === id),
  };
  const parent = { sent: [], postMessage(m) { this.sent.push(m); } };
  const window = { parent, addEventListener: (n, f) => listeners.push(f), removeEventListener() {} };
  vm.runInNewContext(script, { window, document, location: { search: '' }, URLSearchParams, setInterval() {}, clearInterval() {} });
  const answer = (result) => listeners.forEach((f) => f({ source: parent, data: { jsonrpc: '2.0', id: parent.sent.at(-1).id, result } }));
  return { window, parent, body, answer };
}

test('a removed account covers the view with the notice, once', async () => {
  const v = load();
  v.answer({ hostContext: {} });
  await v.window.TV.ready;
  const gone = { isError: true, content: [{ type: 'text', text: 'why' }], structuredContent: { 'trustant/disconnected': 'why' } };
  for (let i = 0; i < 2; i++) {
    const call = assert.rejects(v.window.TV.call('app_version'), /why/);
    await new Promise((r) => setTimeout(r));
    v.answer(gone);
    await call;
  }
  assert.equal(v.body.length, 1);
  assert.equal(v.body[0].children[0].textContent, 'You are disconnected');
  assert.equal(v.body[0].children[1].textContent, 'why');
});

test('any other error leaves the view alone', async () => {
  const v = load();
  v.answer({ hostContext: {} });
  await v.window.TV.ready;
  const call = assert.rejects(v.window.TV.call('x'), /no/);
  await new Promise((r) => setTimeout(r));
  v.answer({ isError: true, content: [{ type: 'text', text: 'no' }], structuredContent: { error: 'no' } });
  await call;
  assert.equal(v.body.length, 0);
});
