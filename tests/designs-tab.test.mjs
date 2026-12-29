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

// The Designs tab on a stub DOM: import, selection, large view, removal.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const code = readFileSync(new URL('../main/web/js/designs-tab.js', import.meta.url), 'utf8');

function element(tag) {
    const classes = new Set();
    return {
        tag, children: [], style: {}, attributes: {}, value: '', clientWidth: 832, clientHeight: 632, open: false,
        classList: {
            add: (c) => classes.add(c),
            contains: (c) => classes.has(c),
            toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)),
        },
        setAttribute(name, value) { this.attributes[name] = value; },
        append(...items) { this.children.push(...items); },
        appendChild(item) { this.children.push(item); },
        replaceChildren(...items) { this.children = items; },
        showModal() { this.open = true; },
        close() { this.open = false; this.onclose(); },
    };
}

const FILES = [{ id: 'shop-abc', name: 'Shop <b>', importedAt: 't1', frames: [
    { id: 'home', name: '<img src=x>', width: 400, height: 800 }, { id: 'cart', name: 'Cart', width: 400, height: 800 }] }];

function page(answers = {}, token = true) {
    const ids = {};
    const calls = [];
    const sent = [];
    const context = vm.createContext({
        appName: 'candyapp', console, setTimeout, encodeURIComponent,
        document: { getElementById: (id) => (ids[id] ??= element(id)), createElement: element },
        window: { addEventListener() {} },
        confirm: () => true,
        addDesignsToChat: (designs) => sent.push(JSON.parse(JSON.stringify(designs))),
        fetch: async (url, options = {}) => {
            calls.push([options.method, url, options.body && JSON.parse(options.body)]);
            const answer = answers[`${options.method} ${url.replace('/api/designs/candyapp', '')}`] ?? { token, files: FILES };
            return { ok: !answer.error, status: answer.error ? 400 : 200, json: async () => answer };
        },
    });
    vm.runInContext(code, context);
    const settle = () => new Promise((done) => setTimeout(done, 5));
    return { $: (id) => context.document.getElementById(id), calls, sent, settle, tab: context.window.TrustantDesigns };
}

const all = (el, test, found = []) => {
    if (test(el)) found.push(el);
    for (const child of el.children) all(child, test, found);
    return found;
};
const labelled = (el, label) => all(el, (e) => e.attributes.ariaLabel === label || e.attributes['aria-label'] === label)[0];

test('shows the pictures, and names only as text', async () => {
    const p = page();
    p.tab.show(true);
    await p.settle();
    const list = p.$('designsList');
    const images = all(list, (e) => e.tag === 'img');
    assert.deepEqual(images.map((i) => i.src), ['home', 'cart'].map((id) => `/api/designs/candyapp/shop-abc/${id}.png?v=t1`));
    assert.equal(images[0].style.aspectRatio, '400 / 800');
    assert.ok(all(list, (e) => e.textContent === '<img src=x>').length === 1);
    assert.ok(!/innerHTML|insertAdjacent|outerHTML/.test(code));
    // Opening the tab again reads again; a second show does not.
    p.tab.show(true);
    assert.equal(p.calls.length, 1);
});

test('without a token it says where to add one', async () => {
    const p = page({ 'GET ': { token: false, files: [] } });
    p.tab.show(true);
    await p.settle();
    assert.equal(p.$('designsNoToken').classList.contains('hidden'), false);
    assert.equal(p.$('designsImport').classList.contains('hidden'), true);
    assert.equal(p.$('designsEmpty').classList.contains('hidden'), true);
});

test('imports the chosen frames and reports the ones that failed', async () => {
    const link = 'https://www.figma.com/design/x';
    const p = page({
        'POST /frames': { name: 'Shop', frames: [{ nodeId: '1:2', name: 'Home', page: 'P' }, { nodeId: '1:3', name: 'Cart', page: 'P' }] },
        'POST /import': { file: 'shop-abc', imported: ['home'], problems: ['Cart: too large'], illustrations: 3 },
    });
    p.tab.show(true);
    await p.settle();
    p.$('designsLink').value = ` ${link} `;
    p.$('designsImport').onsubmit({ preventDefault() {} });
    await p.settle();
    const picker = p.$('designsPicker');
    const go = () => all(picker, (e) => e.tag === 'button').at(-1);
    assert.equal(go().disabled, true);
    for (const name of ['Import Home', 'Import Cart']) {
        const box = labelled(picker, name);
        box.checked = true;
        box.onchange();
    }
    assert.equal(go().textContent, 'Import 2 designs');
    go().onclick();
    await p.settle();
    assert.deepEqual(p.calls.at(-2), ['POST', '/api/designs/candyapp/import', { link, nodeIds: ['1:2', '1:3'] }]);
    assert.equal(p.$('designsStatus').textContent, '1 design imported, with 3 illustrations. Not imported: Cart: too large.');
    assert.equal(picker.classList.contains('hidden'), true);
});

test('a link to one frame has it chosen; a refusal is shown', async () => {
    const answers = { 'POST /frames': { name: 'Shop', frames: [{ nodeId: '1:2', name: 'Home' }] }, 'POST /import': { error: 'Figma refused the token.' } };
    const p = page(answers);
    p.tab.show(true);
    await p.settle();
    p.$('designsLink').value = 'https://www.figma.com/design/x?node-id=1-2';
    p.$('designsImport').onsubmit({ preventDefault() {} });
    await p.settle();
    assert.equal(labelled(p.$('designsPicker'), 'Import Home').checked, true);
    all(p.$('designsPicker'), (e) => e.tag === 'button').at(-1).onclick();
    await p.settle();
    assert.equal(p.$('designsStatus').textContent, 'Figma refused the token.');
    assert.equal(p.$('designsStatus').classList.contains('designs-error'), true);
    // Still there to try again.
    assert.equal(p.$('designsPicker').classList.contains('hidden'), false);
});

test('selects, opens large and adds to the chat', async () => {
    const p = page();
    p.tab.show(true);
    await p.settle();
    const list = p.$('designsList');
    labelled(list, 'View <img src=x> larger').onclick();
    assert.equal(p.$('designDialog').open, true);
    assert.equal(p.$('designStage').children[0].style.width, '300px', 'fits the height');
    p.$('designZoom').onclick();
    assert.equal(p.$('designStage').children[0].style.width, '400px');
    p.$('designNext').onclick();
    assert.equal(p.$('designTitle').textContent, 'Shop <b> / Cart');
    assert.equal(p.$('designNext').disabled, true);
    p.$('designSelect').checked = true;
    p.$('designSelect').onchange();
    p.$('designClose').onclick();
    const every = labelled(list, 'Select every design of Shop <b>');
    assert.deepEqual([every.checked, every.indeterminate], [false, true]);
    assert.equal(p.$('designsCount').textContent, '1 design selected');
    p.$('designsUse').onclick();
    assert.deepEqual(p.sent, [[{ name: 'Shop <b> / Cart', image: 'design/shop-abc/cart.png', description: 'design/shop-abc/cart.md' }]]);
    assert.equal(p.$('designsUse').disabled, true);
});

test('refresh and remove name the right design', async () => {
    const p = page({ 'POST /shop-abc/refresh': { file: 'shop-abc', imported: ['home', 'cart'], problems: [] }, 'DELETE /shop-abc': { ok: true } });
    p.tab.show(true);
    await p.settle();
    labelled(p.$('designsList'), 'Import again Shop <b>').onclick();
    await p.settle();
    assert.equal(p.$('designsStatus').textContent, '2 designs imported.');
    labelled(p.$('designsList'), 'Remove Shop <b>').onclick();
    await p.settle();
    assert.deepEqual(p.calls.filter(([method]) => method !== 'GET').map(([method, url]) => `${method} ${url}`),
        ['POST /api/designs/candyapp/shop-abc/refresh', 'DELETE /api/designs/candyapp/shop-abc']);
});
