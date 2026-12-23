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

// Runs the Figma plugin's code.js against a stand-in for the plugin API that
// refuses what Figma refuses: fill/hug without a layout, text before its font.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('../main/figma-plugin/code.js', import.meta.url), 'utf8');

function start({ existing = 0, pagesLeft = 1, failExport = false } = {}) {
    let ids = 0;
    const loaded = new Set();
    const sent = [];
    class Node {
        constructor(type) {
            Object.assign(this, { type, id: `1:${++ids}`, width: 100, height: 100, x: 0, y: 0, children: [], reactions: [], layoutMode: 'NONE' });
        }
        appendChild(child) { child.parent = this; this.children.push(child); }
        resize(width, height) { assert.ok(width > 0 && height > 0); this.width = width; this.height = height; }
        remove() { this.parent.children = this.parent.children.filter((n) => n !== this); }
        async setReactionsAsync(reactions) { this.reactions = reactions; }
        async exportAsync() { if (failExport) throw new Error('export failed'); return new Uint8Array([1]); }
        set characters(value) { assert.ok(this.fontName && loaded.has(this.fontName.style), 'font not loaded'); this.text = value; }
        set layoutSizingHorizontal(value) { this.size('h', value); }
        set layoutSizingVertical(value) { this.size('v', value); }
        size(axis, value) {
            const inLayout = this.parent && this.parent.layoutMode !== 'NONE';
            if (value === 'FILL') assert.ok(inLayout, 'FILL needs a parent with a layout');
            if (value === 'HUG') assert.ok(this.layoutMode !== 'NONE' || this.type === 'TEXT', 'HUG needs a layout');
            if (value === 'FIXED') assert.ok(inLayout || this.layoutMode !== 'NONE');
            this[axis] = value;
        }
    }
    const page = () => Object.assign(new Node('PAGE'), { flowStartingPoints: [] });
    const first = page();
    for (let i = 0; i < existing; i++) first.appendChild(Object.assign(new Node('FRAME'), { x: 500 }));
    const figma = {
        currentPage: first,
        viewport: { scrollAndZoomIntoView() {} },
        ui: { postMessage: (m) => sent.push(m) },
        showUI() {},
        base64Encode: () => 'iVBORw0KGgo=',
        loadFontAsync: async (font) => { if (font.style === 'Medium') throw new Error('missing'); loaded.add(font.style); },
        createPage: () => { if (pagesLeft-- <= 0) throw new Error('The Starter plan only comes with 3 pages.'); return page(); },
        setCurrentPageAsync: async (p) => { figma.currentPage = p; },
        createFrame: () => new Node('FRAME'),
        createText: () => new Node('TEXT'),
        createRectangle: () => new Node('RECTANGLE'),
        createEllipse: () => new Node('ELLIPSE'),
        createNodeFromSvg: () => new Node('FRAME'),
    };
    vm.runInNewContext(source, { figma, __html__: '' });
    const draw = async (design) => { await figma.ui.onmessage({ type: 'draw', design }); return sent.at(-1); };
    return { figma, first, draw };
}

const design = {
    version: 1, id: 'shop', name: 'Shop', revision: 3,
    screens: [
        { id: 'home', name: 'Home', width: 390, height: 844, layout: { direction: 'column', padding: 16 }, children: [
            { type: 'text', text: 'Buy', fontWeight: 500, width: 'fill', linkTo: 'cart' },
            { type: 'frame', layout: { direction: 'row', justify: 'between' }, width: 'fill', children: [{ type: 'rect', width: 5, height: 5, fill: '#fff8' + '0000' }] },
            { type: 'svg', svg: '<svg></svg>', width: 24, height: 24 },
        ] },
        { id: 'cart', name: 'Cart', width: 390, height: 844, children: [{ type: 'ellipse', x: 7, y: 9, width: 5, height: 5, fill: '#0f0' }] },
    ],
};

test('draws screens, sizes, colours and links, and returns the pictures', async () => {
    const { first, draw } = start();
    const message = await draw(design);
    assert.equal(message.type, 'drawn', message.message);
    const [home, cart] = first.children;
    assert.deepEqual([home.width, home.height, cart.x], [390, 844, 510]);
    const [text, row] = home.children;
    assert.equal(text.h, 'FILL');
    assert.equal(text.textAutoResize, 'HEIGHT');
    assert.equal(text.fontName.style, 'Regular', 'missing weight falls back');
    assert.equal(text.reactions[0].actions[0].destinationId, cart.id);
    assert.deepEqual([row.h, row.v, row.primaryAxisAlignItems], ['FILL', 'HUG', 'SPACE_BETWEEN']);
    assert.deepEqual([cart.children[0].x, cart.children[0].fills[0].color.g], [7, 1]);
    assert.equal(first.flowStartingPoints[0].nodeId, home.id);
    assert.equal(message.result.revision, 3);
    assert.deepEqual([...message.result.screens].map((s) => s.id), ['home', 'cart']);
});

test('uses a new page beside existing work, or the same page when Figma allows no more', async () => {
    const paged = start({ existing: 1 });
    await paged.draw(design);
    assert.equal(paged.first.children.length, 1);
    assert.equal(paged.figma.currentPage.children.length, 2);

    const starter = start({ existing: 1, pagesLeft: 0 });
    assert.equal((await starter.draw(design)).type, 'drawn');
    assert.equal(starter.first.children.length, 3);
    assert.ok(starter.first.children[1].x >= 600, 'does not overlap');
});

test('removes a half-drawn prototype and refuses other files', async () => {
    const { first, draw } = start({ existing: 1, pagesLeft: 0, failExport: true });
    assert.deepEqual({ ...(await draw(design)) }, { type: 'error', message: 'export failed' });
    assert.equal(first.children.length, 1);
    assert.equal((await draw({ version: 2 })).type, 'error');
});
