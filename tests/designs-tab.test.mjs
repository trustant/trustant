// Designs tab (spec/343-figma-modes.md): draws designs that nobody checked, on a
// stub DOM: a design.json can come from a pulled repository.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const code = fs.readFileSync(new URL('../main/web/js/designs-tab.js', import.meta.url), 'utf8');

function element(tag) {
    return {
        tag, style: {}, children: [], attributes: {},
        append(...c) { this.children.push(...c); },
        appendChild(c) { this.children.push(c); },
        setAttribute(k, v) { this.attributes[k] = v; },
        attachShadow() { return (this.shadow = element('shadow')); },
    };
}
const context = vm.createContext({ document: { createElement: element }, window: {} });
vm.runInContext(code, context);
const draw = (screen, onLink, links) =>
    context.window.TrustantDesigns.renderDesign({ id: 'a', width: 390, height: 844, ...screen }, onLink, links).shadow.children[0];

test('layouts become flexboxes, with fill and hug sizes', () => {
    const el = draw({ layout: { direction: 'column', gap: 8, padding: [1, 2, 3, 4], align: 'center' }, children: [
        { type: 'frame', width: 'fill', height: 'fill', layout: { direction: 'row', justify: 'between' }, children: [
            { type: 'text', text: 'Hi', width: 'fill' }, { type: 'rect', width: 10, height: 20, x: 5 }] },
        { type: 'text', text: 'Hug' }] });
    assert.equal(el.style.flexDirection, 'column');
    assert.equal(el.style.padding, '1px 2px 3px 4px');
    assert.equal(el.style.minHeight, '844px');
    const [row, hug] = el.children;
    assert.deepEqual([row.style.alignSelf, row.style.flex, row.style.justifyContent], ['stretch', '1 1 0', 'space-between']);
    assert.deepEqual([row.children[0].style.flex, row.children[1].style.width, row.children[1].style.flexShrink], ['1 1 0', '10px', '0']);
    assert.equal(row.children[1].style.position, 'relative', 'x and y do not apply in a layout');
    assert.deepEqual([hug.textContent, hug.style.whiteSpace], ['Hug', 'pre']);
    const free = draw({ children: [{ type: 'ellipse', x: 5, y: 6, width: 7, height: 8, fill: '#fff' }] }).children[0];
    assert.deepEqual([free.style.position, free.style.left, free.style.borderRadius], ['absolute', '5px', '50%']);
});

test('values that are not of the format do not reach the page', () => {
    const el = draw({ fill: 'url(https://evil.test/)', width: 1e9, layout: { gap: '1px;x', align: 'evil' }, children: [
        { type: 'rect', fill: 'red;x', stroke: 'url(x)', width: '9px', height: -5, opacity: 'x' },
        { type: 'text', text: '<img src=x onerror=alert(1)>', color: 1, fontSize: '9px/1 evil' },
        { type: 'svg', svg: '<svg onload="alert(1)"><script>alert(1)</script></svg>' },
        { type: 'script', text: 'x' }, null, 'x'] });
    assert.deepEqual([el.style.background, el.style.width, el.style.gap, el.style.alignItems], ['#ffffff', '10000px', '0px', 'flex-start']);
    assert.equal(el.children.length, 3);
    const [rect, text, svg] = el.children;
    assert.deepEqual([rect.style.background, rect.style.boxShadow, rect.style.width, rect.style.height], ['transparent', undefined, undefined, '1px']);
    assert.equal(text.textContent, '<img src=x onerror=alert(1)>');
    assert.match(text.style.font, /^400 16px/);
    // As an image it runs nothing; never as markup of the page.
    assert.equal(svg.tag, 'img');
    assert.match(svg.src, /^data:image\/svg\+xml,%3Csvg%20xmlns/);
    assert.ok(!code.includes('innerHTML'));
});

test('stops at the limits of the format', () => {
    let deep = { type: 'rect', width: 1, height: 1 };
    for (let i = 0; i < 40; i++) deep = { type: 'frame', width: 9, height: 9, children: [deep] };
    let depth = 0;
    for (let el = draw({ children: [deep] }); el; el = el.children[0]) depth++;
    assert.equal(depth, 17);
    assert.equal(draw({ children: Array(5000).fill({ type: 'rect', width: 1, height: 1 }) }).children.length, 1500);
});

test('links work only in the large view and only to designs of the page', () => {
    const followed = [];
    const children = [{ type: 'text', text: 'a', linkTo: 'cart' }, { type: 'text', text: 'b', linkTo: 'gone' }];
    const [good, bad] = draw({ children }, (id) => followed.push(id), ['cart']).children;
    good.onclick({ stopPropagation() {} });
    assert.deepEqual(followed, ['cart']);
    assert.equal(bad.onclick, undefined);
    assert.equal(draw({ children }).children[0].onclick, undefined);
});
