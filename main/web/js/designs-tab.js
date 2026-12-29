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

// Designs tab of the Chat panel (spec/355-figma-import.md): imports frames of a
// Figma file into the application and shows their pictures. A design opens large
// with a click, and the selected ones are added to the next chat message.
//
// Loaded by app.html as a plain script. It uses appName from that page, and
// addDesignsToChat(designs) to hand the selection to the chat.
//
// Names come from Figma or from a pulled repository, so they are only ever set
// as text. The server checks the ids that make up the addresses.

(function () {
    'use strict';

    const MAX_IMPORT = 20; // as in figma.go
    const MAX_IN_CHAT = 10; // as in acp/web/design-bridge.ts
    const $ = (id) => document.getElementById(id);

    let files = []; // {id, name, importedAt, frames: [{id, name, width, height}]}
    let shown = false;
    let ready = false;
    let busy = false;
    const selected = new Set(); // "<file>/<frame>"
    const keyOf = (file, frame) => file.id + '/' + frame.id;
    const plural = (n) => (n === 1 ? '1 design' : `${n} designs`);

    const urlOf = (...path) => '/api/designs/' + [appName, ...path].map(encodeURIComponent).join('/');
    const pictureOf = (file, frame) => urlOf(file.id, frame.id + '.png') + '?v=' + encodeURIComponent(file.importedAt);

    function element(tag, className, text) {
        const el = document.createElement(tag);
        if (className) el.className = className;
        if (text !== undefined) el.textContent = text;
        return el;
    }

    function button(text, onclick, label) {
        const el = element('button', 'nu-btn nu-btn-compact', text);
        el.type = 'button';
        el.onclick = onclick;
        if (label) el.setAttribute('aria-label', label);
        return el;
    }

    function checkbox(label, onChange) {
        const input = element('input');
        input.type = 'checkbox';
        input.setAttribute('aria-label', label);
        input.onchange = () => onChange(input.checked);
        return input;
    }

    function picture(file, frame) {
        const img = element('img');
        img.loading = 'lazy';
        img.alt = '';
        img.src = pictureOf(file, frame);
        return img;
    }

    // -------------------------------------------------------------- requests

    async function call(method, url, body) {
        const resp = await fetch(url, {
            method,
            ...(body ? { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) } : {}),
        });
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok) throw new Error(data.error || 'HTTP ' + resp.status);
        return data;
    }

    function say(text, isError) {
        $('designsStatus').textContent = text;
        $('designsStatus').classList.toggle('designs-error', Boolean(isError));
        $('designsStatus').classList.toggle('hidden', !text);
    }

    /** Run one request at a time, saying what it does and how it went. */
    async function run(text, task) {
        if (busy) return;
        busy = true;
        $('designsView').classList.toggle('designs-busy', true);
        say(text);
        try {
            say(await task() || '');
        } catch (error) {
            say(error.message, true);
        }
        busy = false;
        $('designsView').classList.toggle('designs-busy', false);
        showPicker();
    }

    async function refresh() {
        const data = await call('GET', urlOf());
        files = Array.isArray(data.files) ? data.files : [];
        const known = new Set(files.flatMap((file) => file.frames.map((frame) => keyOf(file, frame))));
        for (const key of [...selected]) if (!known.has(key)) selected.delete(key);
        $('designsNoToken').classList.toggle('hidden', Boolean(data.token));
        $('designsImport').classList.toggle('hidden', !data.token);
        $('designsEmpty').classList.toggle('hidden', files.length > 0 || !data.token);
        showFiles();
    }

    const outcome = (result) => {
        const n = result.illustrations || 0;
        const art = n === 0 ? '' : n === 1 ? ', with 1 illustration' : `, with ${n} illustrations`;
        const done = `${plural(result.imported.length)} imported${art}.`;
        return result.problems.length ? `${done} Not imported: ${result.problems.join('; ')}.` : done;
    };

    // ---------------------------------------------------------------- import

    let found = null; // {link, name, frames: [{nodeId, name, page}], chosen: Set}

    function find() {
        const link = $('designsLink').value.trim();
        if (!link) return;
        found = null;
        run('Reading the Figma file…', async () => {
            const data = await call('POST', urlOf('frames'), { link });
            if (data.frames.length === 0) throw new Error('There are no frames in this Figma page.');
            found = { link, name: data.name, frames: data.frames, chosen: new Set() };
            // A link to one frame means that frame.
            if (data.frames.length === 1) found.chosen.add(data.frames[0].nodeId);
        });
    }

    function importChosen() {
        const { link, chosen } = found;
        run(`Importing ${plural(chosen.size)}…`, async () => {
            const result = await call('POST', urlOf('import'), { link, nodeIds: [...chosen] });
            found = null;
            $('designsLink').value = '';
            await refresh();
            return outcome(result);
        });
    }

    function showPicker() {
        const box = $('designsPicker');
        box.classList.toggle('hidden', !found);
        if (!found) {
            box.replaceChildren();
            return;
        }
        const go = button('', importChosen);
        go.classList.add('nu-btn-primary');
        const count = () => {
            const n = found.chosen.size;
            go.textContent = n > MAX_IMPORT ? `At most ${MAX_IMPORT}` : n ? `Import ${plural(n)}` : 'Import';
            go.disabled = n === 0 || n > MAX_IMPORT;
        };
        const list = element('div', 'designs-frames');
        for (const frame of found.frames) {
            const label = element('label');
            const input = checkbox('Import ' + frame.name, (on) => {
                if (on) found.chosen.add(frame.nodeId);
                else found.chosen.delete(frame.nodeId);
                count();
            });
            input.checked = found.chosen.has(frame.nodeId);
            label.append(input, element('span', '', frame.name), element('small', '', frame.page || ''));
            list.appendChild(label);
        }
        const bar = element('div', 'designs-bar');
        bar.append(element('strong', '', `Frames of ${found.name}`), button('Cancel', () => { found = null; showPicker(); }), go);
        box.replaceChildren(bar, list);
        count();
    }

    // ------------------------------------------------------------- the files

    let boxes = []; // {file, input, frames: [{key, input}]}

    /** Checkboxes and the bar follow `selected`, without drawing again. */
    function showSelection() {
        for (const box of boxes) {
            let on = 0;
            for (const frame of box.frames) {
                frame.input.checked = selected.has(frame.key);
                if (frame.input.checked) on++;
            }
            box.input.checked = on === box.frames.length;
            box.input.indeterminate = on > 0 && on < box.frames.length;
        }
        const n = selected.size;
        $('designsBar').classList.toggle('hidden', files.length === 0);
        $('designsCount').textContent = n === 0 ? 'Select designs to build them'
            : n > MAX_IN_CHAT ? `${plural(n)} selected: a message takes at most ${MAX_IN_CHAT}` : `${plural(n)} selected`;
        $('designsUse').disabled = n === 0 || n > MAX_IN_CHAT;
        $('designsClear').classList.toggle('hidden', n === 0);
        if (large) $('designSelect').checked = selected.has(keyOf(large.file, large.file.frames[large.index]));
    }

    function select(keys, on) {
        for (const key of keys) {
            if (on) selected.add(key);
            else selected.delete(key);
        }
        showSelection();
    }

    function remove(file, frame) {
        const what = frame ? `"${frame.name}"` : `the ${plural(file.frames.length)} of "${file.name}"`;
        if (!confirm(`Remove ${what} from the application? The Figma file is not changed.`)) return;
        run('Removing…', async () => {
            await call('DELETE', frame ? urlOf(file.id, frame.id) : urlOf(file.id));
            await refresh();
        });
    }

    function showFiles() {
        boxes = [];
        const list = $('designsList');
        const top = list.scrollTop;
        list.replaceChildren(...files.map((file) => {
            const section = element('section', 'designs-page');
            const head = element('div', 'designs-page-head');
            const label = element('label');
            const all = checkbox('Select every design of ' + file.name, (on) => select(file.frames.map((f) => keyOf(file, f)), on));
            label.append(all, element('h3', '', file.name), element('small', '', plural(file.frames.length)));
            head.append(
                label,
                button('Refresh', () => run('Reading the Figma file…', async () => {
                    const result = await call('POST', urlOf(file.id, 'refresh'));
                    await refresh();
                    return outcome(result);
                }), 'Import again ' + file.name),
                button('Remove', () => remove(file), 'Remove ' + file.name));
            const grid = element('div', 'designs-grid');
            const box = { file, input: all, frames: [] };
            file.frames.forEach((frame, index) => {
                const card = element('div', 'design-item');
                const open = element('button', 'design-thumb');
                open.type = 'button';
                open.title = 'View larger';
                open.setAttribute('aria-label', `View ${frame.name} larger`);
                open.onclick = () => openLarge(file, index);
                const img = picture(file, frame);
                // Keeps the place of a picture that is not loaded yet.
                if (frame.width > 0 && frame.height > 0) img.style.aspectRatio = `${frame.width} / ${frame.height}`;
                open.appendChild(img);
                const name = element('label');
                const input = checkbox('Select ' + frame.name, (on) => select([keyOf(file, frame)], on));
                name.append(input, element('span', '', frame.name));
                name.title = frame.name;
                card.append(open, name);
                grid.appendChild(card);
                box.frames.push({ key: keyOf(file, frame), input });
            });
            section.append(head, grid);
            boxes.push(box);
            return section;
        }));
        list.scrollTop = top;
        showSelection();
    }

    // ------------------------------------------------------------ large view

    let large = null; // {file, index, fit}

    function openLarge(file, index) {
        large = { file, index, fit: true };
        if (!$('designDialog').open) $('designDialog').showModal();
        showLarge();
    }

    function showLarge() {
        const { file, index, fit } = large;
        const frame = file.frames[index];
        $('designTitle').textContent = `${file.name} / ${frame.name}`;
        $('designPrev').disabled = index === 0;
        $('designNext').disabled = index === file.frames.length - 1;
        $('designZoom').textContent = fit ? 'Full size' : 'Fit';
        const stage = $('designStage');
        const img = picture(file, frame);
        img.className = 'design-large';
        img.alt = frame.name;
        // Fit the width, and the height down to a readable half size; the rest scrolls.
        const width = frame.width > 0 ? frame.width : 1000;
        const height = frame.height > 0 ? frame.height : 1000;
        const scale = fit ? Math.min((stage.clientWidth - 32) / width, Math.max((stage.clientHeight - 32) / height, 0.5), 2) : 1;
        img.style.width = Math.round(width * scale) + 'px';
        stage.replaceChildren(img);
        stage.scrollTop = 0;
        showSelection();
    }

    function goTo(index) {
        if (large && index >= 0 && index < large.file.frames.length) openLarge(large.file, index);
    }

    // ----------------------------------------------------------------- setup

    function addToChat() {
        const designs = files.flatMap((file) => file.frames.filter((frame) => selected.has(keyOf(file, frame))).map((frame) => ({
            name: `${file.name} / ${frame.name}`,
            image: `design/${file.id}/${frame.id}.png`,
            description: `design/${file.id}/${frame.id}.md`,
        })));
        if (designs.length === 0 || designs.length > MAX_IN_CHAT) return;
        addDesignsToChat(designs);
        selected.clear();
        showSelection();
    }

    function setUp() {
        $('designsImport').onsubmit = (event) => { event.preventDefault(); find(); };
        $('designsUse').onclick = addToChat;
        $('designsClear').onclick = () => { selected.clear(); showSelection(); };
        $('designPrev').onclick = () => goTo(large.index - 1);
        $('designNext').onclick = () => goTo(large.index + 1);
        $('designZoom').onclick = () => { large.fit = !large.fit; showLarge(); };
        $('designClose').onclick = () => $('designDialog').close();
        $('designSelect').onchange = () => select([keyOf(large.file, large.file.frames[large.index])], $('designSelect').checked);
        const dialog = $('designDialog');
        dialog.onclose = () => { large = null; $('designStage').replaceChildren(); };
        dialog.onclick = (event) => { if (event.target === dialog) dialog.close(); };
        dialog.onkeydown = (event) => {
            if (event.key === 'ArrowLeft') goTo(large.index - 1);
            if (event.key === 'ArrowRight') goTo(large.index + 1);
        };
        window.addEventListener('resize', () => { if (large && large.fit) showLarge(); });
    }

    /** Called by app.html whenever the tabs change. */
    function show(on) {
        if (on === shown) return;
        shown = on;
        if (!on || busy) return;
        if (!ready) { ready = true; setUp(); }
        refresh().catch((error) => say('The designs cannot be read: ' + error.message, true));
    }

    window.TrustantDesigns = { show };
})();
