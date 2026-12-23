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

// Designs tab of the Chat panel (spec/343-figma-modes.md): the pages made in the
// chat's Design mode, each with its designs as thumbnails. A design opens large
// with a click, and the selected ones go to a Build message in the chat.
//
// Loaded by app.html as a plain script. It uses appName from that page, and
// useDesignsInBuild(selection) to hand the selection to the chat.
//
// A design.json may come from a pulled repository, so nothing in it is trusted:
// numbers, colours and names are checked, text is set as text, and svg is shown
// as an image, which cannot run scripts or load anything.

(function () {
    'use strict';

    const POLL_MS = 3000;
    const THUMB_WIDTH = 200;
    const MAX_NODES = 1500; // as in trustant-runtime.ts
    const MAX_DEPTH = 16;
    const $ = (id) => document.getElementById(id);

    // ------------------------------------------------------------ rendering

    const COLOR = /^#(?:[0-9a-f]{3}|[0-9a-f]{6}|[0-9a-f]{8})$/i;
    const FLEX = { start: 'flex-start', center: 'center', end: 'flex-end', between: 'space-between' };

    function number(value, min, max, fallback) {
        return typeof value === 'number' && Number.isFinite(value) ? Math.min(max, Math.max(min, value)) : fallback;
    }
    const color = (value, fallback) => (typeof value === 'string' && COLOR.test(value) ? value : fallback);
    const object = (value) => (value && typeof value === 'object' && !Array.isArray(value) ? value : null);

    function applyLayout(style, layout) {
        style.display = 'flex';
        style.flexDirection = layout.direction === 'row' ? 'row' : 'column';
        style.gap = number(layout.gap, 0, 2000, 0) + 'px';
        const p = layout.padding;
        style.padding = (Array.isArray(p) && p.length === 4 ? p : [p, p, p, p])
            .map((side) => number(side, 0, 2000, 0) + 'px').join(' ');
        style.alignItems = FLEX[layout.align] || 'flex-start';
        style.justifyContent = FLEX[layout.justify] || 'flex-start';
    }

    /** Width and height: pixels, "fill" the parent's layout, or hug the content. */
    function applySize(style, node, parentLayout) {
        for (const [key, main] of [['width', 'row'], ['height', 'column']]) {
            const size = node[key];
            if (typeof size === 'number') {
                style[key] = number(size, 1, 20000, 1) + 'px';
                if (parentLayout && parentLayout.direction === main) style.flexShrink = '0';
            } else if (size === 'fill' && parentLayout) {
                if ((parentLayout.direction === 'row' ? 'row' : 'column') === main) {
                    style.flex = '1 1 0';
                    style[main === 'row' ? 'minWidth' : 'minHeight'] = '0';
                } else {
                    style.alignSelf = 'stretch';
                }
            }
        }
    }

    function buildNode(node, parentLayout, depth, state) {
        if (!object(node) || depth > MAX_DEPTH || ++state.nodes > MAX_NODES) return null;
        const layout = node.type === 'frame' ? object(node.layout) : null;
        const el = document.createElement(node.type === 'svg' ? 'img' : 'div');
        const style = el.style;
        style.boxSizing = 'border-box';
        style.position = parentLayout ? 'relative' : 'absolute';
        if (!parentLayout) {
            style.left = number(node.x, -20000, 20000, 0) + 'px';
            style.top = number(node.y, -20000, 20000, 0) + 'px';
        }
        applySize(style, node, parentLayout);
        style.opacity = String(number(node.opacity, 0, 1, 1));

        if (node.type === 'text') {
            el.textContent = String(node.text === undefined ? '' : node.text).slice(0, 5000);
            style.font = `${number(node.fontWeight, 100, 900, 400)} ${number(node.fontSize, 1, 500, 16)}px/1.25 Inter, system-ui, sans-serif`;
            style.color = color(node.color, '#111111');
            style.textAlign = ['center', 'right'].includes(node.textAlign) ? node.textAlign : 'left';
            style.whiteSpace = node.width === undefined || node.width === 'hug' ? 'pre' : 'pre-wrap';
            style.overflowWrap = 'anywhere';
        } else if (node.type === 'svg') {
            let svg = String(node.svg || '').trim().slice(0, 20000);
            // Models leave it out; an image needs it.
            if (!/\sxmlns\s*=/.test(svg)) svg = svg.replace(/^<svg/i, '<svg xmlns="http://www.w3.org/2000/svg"');
            el.alt = '';
            el.src = 'data:image/svg+xml,' + encodeURIComponent(svg);
            style.objectFit = 'contain';
        } else if (node.type === 'frame' || node.type === 'rect' || node.type === 'ellipse') {
            style.background = color(node.fill, 'transparent');
            const stroke = color(node.stroke, '');
            if (stroke) style.boxShadow = `inset 0 0 0 ${number(node.strokeWidth, 0, 200, 1)}px ${stroke}`;
            style.borderRadius = node.type === 'ellipse' ? '50%' : number(node.radius, 0, 2000, 0) + 'px';
            if (node.type === 'frame') {
                style.overflow = 'hidden';
                if (layout) applyLayout(style, layout);
                addChildren(el, node.children, layout, depth, state);
            }
        } else {
            return null;
        }

        if (state.onLink && typeof node.linkTo === 'string' && state.links.has(node.linkTo)) {
            const target = node.linkTo;
            style.cursor = 'pointer';
            el.setAttribute('role', 'link');
            el.setAttribute('tabindex', '0');
            const follow = (event) => {
                event.stopPropagation();
                state.onLink(target);
            };
            el.onclick = follow;
            el.onkeydown = (event) => { if (event.key === 'Enter') follow(event); };
        }
        return el;
    }

    function addChildren(parent, children, layout, depth, state) {
        for (const child of Array.isArray(children) ? children : []) {
            const el = buildNode(child, layout, depth + 1, state);
            if (el) parent.appendChild(el);
        }
    }

    const screenWidth = (screen) => number(screen.width, 100, 10000, 390);

    /**
     * Draw a design at its own size. It grows past its height rather than cut
     * content. The shadow root keeps the styles of this page out.
     */
    function renderDesign(screen, onLink, links) {
        const host = document.createElement('div');
        host.className = 'design-render';
        const root = host.attachShadow({ mode: 'open' });
        const el = document.createElement('div');
        const layout = object(screen.layout);
        const style = el.style;
        style.position = 'relative';
        style.boxSizing = 'border-box';
        style.overflow = 'hidden';
        style.width = screenWidth(screen) + 'px';
        style.minHeight = number(screen.height, 100, 10000, 844) + 'px';
        style.background = color(screen.fill, '#ffffff');
        if (layout) applyLayout(style, layout);
        addChildren(el, screen.children, layout, 0, { nodes: 0, onLink, links: new Set(links || []) });
        root.appendChild(el);
        return host;
    }

    /** Scale a rendered design, and give its box the scaled size. */
    function scaleDesign(box, host, screen, scale) {
        host.style.width = screenWidth(screen) + 'px';
        host.style.transform = `scale(${scale})`;
        host.style.transformOrigin = '0 0';
        box.style.width = Math.round(screenWidth(screen) * scale) + 'px';
        box.style.height = Math.round(host.offsetHeight * scale) + 'px';
    }

    // ------------------------------------------------------------- the pages

    let pages = [];
    let tag = '';
    let shown = false;
    let timer = null;
    let loading = false;
    let focusPage = '';
    const selected = new Map(); // page id -> Set of design ids

    /** Keep only what can be shown and named, once for the whole tab. */
    function cleanPages(data) {
        return (Array.isArray(data && data.pages) ? data.pages : []).map((page) => {
            const seen = new Set();
            const screens = (Array.isArray(page.screens) ? page.screens : []).filter((screen) => {
                if (!object(screen) || typeof screen.id !== 'string' || seen.has(screen.id)) return false;
                seen.add(screen.id);
                return true;
            });
            return { id: String(page.id), name: String(page.name || page.id).slice(0, 100), screens };
        }).filter((page) => page.screens.length > 0);
    }

    function selection() {
        return pages.map((page) => ({
            page: page.id,
            designs: page.screens.map((s) => s.id).filter((id) => selected.get(page.id)?.has(id)),
        })).filter((entry) => entry.designs.length > 0);
    }

    function select(page, ids, on) {
        const set = selected.get(page.id) || new Set();
        for (const id of ids) {
            if (on) set.add(id);
            else set.delete(id);
        }
        selected.set(page.id, set);
        showSelection();
    }

    function checkbox(label, onChange) {
        const input = document.createElement('input');
        input.type = 'checkbox';
        input.setAttribute('aria-label', label);
        input.onchange = () => onChange(input.checked);
        return input;
    }

    const titleOf = (screen) => String(screen.name || screen.id).slice(0, 100);
    let pageBoxes = []; // {page, input, designs: [{id, input}]}

    /** Checkboxes and the bar follow `selected`, without drawing again. */
    function showSelection() {
        let count = 0;
        for (const box of pageBoxes) {
            const set = selected.get(box.page.id) || new Set();
            let on = 0;
            for (const design of box.designs) {
                design.input.checked = set.has(design.id);
                if (design.input.checked) on++;
            }
            box.input.checked = on === box.designs.length;
            box.input.indeterminate = on > 0 && on < box.designs.length;
            count += on;
        }
        $('designsCount').textContent = count === 0 ? 'Select designs to build them'
            : count === 1 ? '1 design selected' : `${count} designs selected`;
        $('designsUse').disabled = count === 0;
        $('designsClear').classList.toggle('hidden', count === 0);
        const open = large && pages[large.page];
        if (open) $('designSelect').checked = Boolean(selected.get(open.id)?.has(open.screens[large.design].id));
    }

    function showPages() {
        pageBoxes = [];
        const list = $('designsList');
        const top = list.scrollTop;
        const thumbs = [];
        $('designsEmpty').classList.toggle('hidden', pages.length > 0);
        list.replaceChildren(...pages.map((page, pageIndex) => {
            const section = document.createElement('section');
            section.className = 'designs-page';
            section.dataset.page = page.id;
            const head = document.createElement('label');
            head.className = 'designs-page-head';
            const all = checkbox('Select the page ' + page.name, (on) => select(page, page.screens.map((s) => s.id), on));
            const title = document.createElement('h3');
            title.textContent = page.name;
            const count = document.createElement('small');
            count.textContent = page.screens.length === 1 ? '1 design' : `${page.screens.length} designs`;
            head.append(all, title, count);
            const grid = document.createElement('div');
            grid.className = 'designs-grid';
            const boxes = page.screens.map((screen, index) => {
                const card = document.createElement('div');
                card.className = 'design-item';
                const open = document.createElement('button');
                open.type = 'button';
                open.className = 'design-thumb';
                open.title = 'View larger';
                open.setAttribute('aria-label', `View ${titleOf(screen)} larger`);
                open.onclick = () => openLarge(pageIndex, index);
                const box = document.createElement('div');
                const host = renderDesign(screen);
                box.appendChild(host);
                open.appendChild(box);
                thumbs.push([box, host, screen]);
                const label = document.createElement('label');
                const input = checkbox('Select ' + titleOf(screen), (on) => select(page, [screen.id], on));
                const name = document.createElement('span');
                name.textContent = titleOf(screen);
                label.append(input, name);
                card.append(open, label);
                grid.appendChild(card);
                return { id: screen.id, input };
            });
            section.append(head, grid);
            pageBoxes.push({ page, input: all, designs: boxes });
            return section;
        }));
        // Heights can be read only once everything is in the page.
        for (const [box, host, screen] of thumbs) scaleDesign(box, host, screen, THUMB_WIDTH / screenWidth(screen));
        list.scrollTop = top;
        showSelection();
        showFocus();
    }

    /** Bring a page asked for by the chat into view, when it has arrived. */
    function showFocus() {
        if (!focusPage || !shown) return;
        const section = [...$('designsList').children].find((el) => el.dataset.page === focusPage);
        if (!section) return;
        focusPage = '';
        section.scrollIntoView({ block: 'start' });
    }

    async function refresh() {
        if (loading) return;
        loading = true;
        try {
            const resp = await fetch('/api/designs/' + encodeURIComponent(appName), tag ? { headers: { 'If-None-Match': tag } } : {});
            if (resp.status !== 304) {
                const data = await resp.json();
                if (!resp.ok) throw new Error(data.error || 'HTTP ' + resp.status);
                tag = resp.headers.get('ETag') || '';
                pages = cleanPages(data);
                keepLarge();
                showPages();
            }
            $('designsError').classList.add('hidden');
        } catch (error) {
            $('designsError').textContent = 'The designs cannot be read: ' + error.message;
            $('designsError').classList.remove('hidden');
        }
        loading = false;
    }

    // ------------------------------------------------------------ large view

    let large = null; // {page, design: indexes, ids: [page id, design id], fit}

    function openLarge(page, design) {
        large = { page, design, fit: true, ids: [pages[page].id, pages[page].screens[design].id] };
        const dialog = $('designDialog');
        if (!dialog.open) dialog.showModal();
        showLarge();
    }

    function showLarge() {
        const page = pages[large.page];
        const screen = page.screens[large.design];
        $('designTitle').textContent = `${page.name} / ${titleOf(screen)}`;
        $('designPrev').disabled = large.design === 0;
        $('designNext').disabled = large.design === page.screens.length - 1;
        $('designZoom').textContent = large.fit ? 'Full size' : 'Fit';
        const stage = $('designStage');
        const box = document.createElement('div');
        box.className = 'design-large';
        const host = renderDesign(screen, (id) => goTo(page.screens.findIndex((s) => s.id === id)), page.screens.map((s) => s.id));
        box.appendChild(host);
        stage.replaceChildren(box);
        stage.scrollTop = 0;
        // Fit the width, and the height down to a readable half size; the rest scrolls.
        const width = (stage.clientWidth - 32) / screenWidth(screen);
        const height = (stage.clientHeight - 32) / host.offsetHeight;
        scaleDesign(box, host, screen, large.fit ? Math.min(width, Math.max(height, 0.5), 2) : 1);
        showSelection();
    }

    function goTo(design) {
        if (!large || design < 0 || design >= pages[large.page].screens.length) return;
        openLarge(large.page, design);
    }

    /** After a refresh the open design may have moved, changed or gone. */
    function keepLarge() {
        if (!large) return;
        const page = pages.findIndex((p) => p.id === large.ids[0]);
        const design = page < 0 ? -1 : pages[page].screens.findIndex((s) => s.id === large.ids[1]);
        if (design < 0) {
            $('designDialog').close();
            large = null;
            return;
        }
        large.page = page;
        large.design = design;
        showLarge();
    }

    function setUp() {
        $('designsUse').onclick = () => {
            const chosen = selection();
            if (chosen.length === 0) return;
            useDesignsInBuild(chosen);
            selected.clear();
            showSelection();
        };
        $('designsClear').onclick = () => { selected.clear(); showSelection(); };
        $('designPrev').onclick = () => goTo(large.design - 1);
        $('designNext').onclick = () => goTo(large.design + 1);
        $('designZoom').onclick = () => { large.fit = !large.fit; showLarge(); };
        $('designClose').onclick = () => $('designDialog').close();
        $('designSelect').onchange = () => {
            const page = pages[large.page];
            select(page, [page.screens[large.design].id], $('designSelect').checked);
        };
        const dialog = $('designDialog');
        dialog.onclose = () => { large = null; $('designStage').replaceChildren(); };
        dialog.onclick = (event) => { if (event.target === dialog) dialog.close(); };
        dialog.onkeydown = (event) => {
            if (event.key === 'ArrowLeft') goTo(large.design - 1);
            if (event.key === 'ArrowRight') goTo(large.design + 1);
        };
        window.addEventListener('resize', () => { if (large && large.fit) showLarge(); });
    }

    let ready = false;

    /** Called by app.html whenever the tabs change. Polls only while shown. */
    function show(on) {
        if (on === shown) return;
        shown = on;
        clearInterval(timer);
        if (!on) return;
        if (!ready) { ready = true; setUp(); }
        refresh();
        showFocus();
        timer = setInterval(refresh, POLL_MS);
    }

    window.TrustantDesigns = { show, renderDesign, focus: (page) => { focusPage = String(page || ''); showFocus(); } };
})();
