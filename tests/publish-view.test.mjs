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

// The PUBLISH tab (spec/22-mcpserver.md §7): a finished publish shows the
// published address as a large link that opens the app; a failed one does not.
// Run: node --test tests/publish-view.test.mjs

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const html = readFileSync(new URL('../main/mcpview-publish.html', import.meta.url), 'utf8');
const script = html.match(/<script>([\s\S]*?)<\/script>/)[1];

class El {
  constructor() { this.className = ''; this.textContent = ''; this.value = ''; this.href = ''; }
  get classList() {
    return { toggle: (c, v) => { const s = new Set(this.className.split(' ').filter(Boolean)); if (v) s.add(c); else s.delete(c); this.className = [...s].join(' '); } };
  }
  get shown() { return !this.className.split(' ').includes('hidden'); }
  focus() {}
}

async function load(job, url) {
  const ids = {}, opened = [];
  const $ = (id) => (ids[id] ||= new El());
  const state = { app: 'shop', license: { valid: true }, production: { configured: true, apihost: 'https://h.io', user: 'shop', url }, job };
  const TV = { call: async () => ({ structuredContent: state }), data: (r) => r.structuredContent, say() {}, notice() {}, open: (u) => opened.push(u) };
  vm.runInNewContext(script, { document: { getElementById: $ }, TV, URL, setInterval, clearInterval, Promise });
  await new Promise((r) => setTimeout(r, 5));
  return { $, opened };
}

const done = { app: 'shop', kind: 'publish', state: 'done', finished: 1, result: {} };

test('a published app has a large link that opens it', async () => {
  const { $, opened } = await load(done, 'https://shop.h.io');
  const link = $('publishedLink');
  assert.ok(link.shown);
  assert.match(link.textContent, /^https:\/\/shop\.h\.io/);
  link.onclick({ preventDefault() {} });
  assert.deepEqual(opened, ['https://shop.h.io']);
  assert.match(html, /\.published \{[^}]*font-size:22px/);
});

test('no link after a failure, or for an address that is not one', async () => {
  assert.ok(!(await load({ ...done, state: 'failed', error: 'x' }, 'https://shop.h.io')).$('publishedLink').shown);
  assert.ok(!(await load(done, 'javascript:alert(1)')).$('publishedLink').shown);
});
