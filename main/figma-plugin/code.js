// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

// Trustant's Figma plugin, main thread: draws a design.json (spec/343-figma-modes.md).
// Plain JavaScript without a build step; no `?.`, `??` or spread, which Figma's
// plugin sandbox did not always accept.

figma.showUI(__html__, { width: 360, height: 440, themeColors: true });

/** The key of this file, for its link. Figma may refuse it to a plugin. */
function fileKey() {
  try {
    return figma.fileKey || '';
  } catch (error) {
    return '';
  }
}

/** The connection outlives the window. Without storage, ask for a new code. */
const CONNECTION = 'trustant-connection';
async function savedConnection() {
  try {
    return await figma.clientStorage.getAsync(CONNECTION) || null;
  } catch (error) {
    return null;
  }
}

figma.ui.onmessage = async (message) => {
  if (!message) return;
  if (message.type === 'ready') {
    figma.ui.postMessage({ type: 'init', fileKey: fileKey(), connection: await savedConnection() });
    return;
  }
  if (message.type === 'connection') {
    try {
      await figma.clientStorage.setAsync(CONNECTION, message.connection);
    } catch (error) {
      // Only means a new code the next time.
    }
    return;
  }
  if (message.type !== 'draw') return;
  try {
    figma.ui.postMessage({ type: 'drawn', result: await draw(message.design) });
  } catch (error) {
    const text = error && error.message ? error.message : String(error);
    figma.ui.postMessage({ type: 'error', message: text });
  }
};

const FONT = 'Inter';
const STYLES = { 400: 'Regular', 500: 'Medium', 600: 'Semi Bold', 700: 'Bold' };
const ALIGN = { start: 'MIN', center: 'CENTER', end: 'MAX', between: 'SPACE_BETWEEN' };
const GAP = 120;
const MAX_PICTURE_SIDE = 2048;

/** Load the weights; a missing one falls back to Regular, which must load. */
async function loadFonts() {
  const regular = { family: FONT, style: STYLES[400] };
  await figma.loadFontAsync(regular);
  const fonts = { 400: regular };
  for (const weight of [500, 600, 700]) {
    const font = { family: FONT, style: STYLES[weight] };
    try {
      await figma.loadFontAsync(font);
      fonts[weight] = font;
    } catch (error) {
      fonts[weight] = regular;
    }
  }
  return fonts;
}

/**
 * #rgb, #rrggbb or #rrggbbaa as a Figma paint list; nothing means no paint.
 * @returns {SolidPaint[]}
 */
function paints(color) {
  if (!color) return [];
  let hex = color.slice(1);
  if (hex.length === 3) hex = hex.replace(/./g, '$&$&');
  const part = (at) => parseInt(hex.slice(at, at + 2), 16) / 255;
  return [{
    type: 'SOLID',
    color: { r: part(0), g: part(2), b: part(4) },
    opacity: hex.length === 8 ? part(6) : 1,
  }];
}

function applyLayout(frame, layout) {
  frame.layoutMode = layout.direction === 'row' ? 'HORIZONTAL' : 'VERTICAL';
  frame.itemSpacing = layout.gap || 0;
  const padding = Array.isArray(layout.padding)
    ? layout.padding
    : [layout.padding || 0, layout.padding || 0, layout.padding || 0, layout.padding || 0];
  frame.paddingTop = padding[0];
  frame.paddingRight = padding[1];
  frame.paddingBottom = padding[2];
  frame.paddingLeft = padding[3];
  frame.primaryAxisAlignItems = ALIGN[layout.justify || 'start'];
  frame.counterAxisAlignItems = ALIGN[layout.align || 'start'];
}

/** Sizes go last: hug and fill are accepted only once the layouts exist. */
function applySize(node, spec, parentHasLayout) {
  const width = typeof spec.width === 'number' ? spec.width : node.width;
  const height = typeof spec.height === 'number' ? spec.height : node.height;
  if (width !== node.width || height !== node.height) node.resize(width, height);
  if (spec.type === 'text') {
    if (typeof spec.height === 'number') node.textAutoResize = 'NONE';
    else if (typeof spec.width === 'number' || spec.width === 'fill') node.textAutoResize = 'HEIGHT';
  }
  const sizing = (value) => {
    if (value === 'fill') return 'FILL';
    if (typeof value === 'number') return 'FIXED';
    return spec.layout || spec.type === 'text' ? 'HUG' : 'FIXED';
  };
  if (spec.layout) {
    node.layoutSizingHorizontal = sizing(spec.width);
    node.layoutSizingVertical = sizing(spec.height);
  } else if (parentHasLayout) {
    if (spec.width === 'fill') node.layoutSizingHorizontal = 'FILL';
    if (spec.height === 'fill') node.layoutSizingVertical = 'FILL';
  }
}

function build(spec, parent, parentHasLayout, fonts, links) {
  let node;
  if (spec.type === 'text') {
    node = figma.createText();
    node.fontName = fonts[spec.fontWeight || 400];
    node.fontSize = spec.fontSize || 16;
    node.characters = spec.text;
    node.fills = paints(spec.color || '#111111');
    if (spec.textAlign) node.textAlignHorizontal = spec.textAlign.toUpperCase();
  } else if (spec.type === 'svg') {
    node = figma.createNodeFromSvg(spec.svg);
  } else {
    node = spec.type === 'frame' ? figma.createFrame()
      : spec.type === 'ellipse' ? figma.createEllipse()
        : figma.createRectangle();
    node.fills = paints(spec.fill);
    if (spec.stroke) {
      node.strokes = paints(spec.stroke);
      node.strokeWeight = spec.strokeWidth === undefined ? 1 : spec.strokeWidth;
    }
    if (spec.radius !== undefined && spec.type !== 'ellipse') node.cornerRadius = spec.radius;
  }
  parent.appendChild(node);
  node.name = spec.name || (spec.type === 'text' ? spec.text.slice(0, 40) || 'text' : spec.type);
  if (spec.opacity !== undefined) node.opacity = spec.opacity;
  if (spec.layout) applyLayout(node, spec.layout);
  for (const child of spec.children || []) build(child, node, Boolean(spec.layout), fonts, links);
  applySize(node, spec, parentHasLayout);
  if (!parentHasLayout) {
    node.x = spec.x || 0;
    node.y = spec.y || 0;
  }
  if (spec.linkTo) links.push([node, spec.linkTo]);
}

/** A new page, so nothing the user made is touched. An empty one is reused. */
async function choosePage(name) {
  if (figma.currentPage.children.length === 0) return figma.currentPage;
  try {
    const page = figma.createPage();
    page.name = name;
    await figma.setCurrentPageAsync(page);
    return page;
  } catch (error) {
    // Starter files have at most three pages: draw beside what is there.
    return figma.currentPage;
  }
}

async function draw(design) {
  if (!design || design.version !== 1 || !Array.isArray(design.screens) || design.screens.length === 0) {
    throw new Error('This is not a Trustant prototype, or it was made by a newer version.');
  }
  const fonts = await loadFonts();
  const page = await choosePage(`${design.name} (${design.revision})`);
  let x = 0;
  for (const node of page.children) x = Math.max(x, node.x + node.width + GAP);
  const frames = {};
  const links = [];
  try {
    for (const screen of design.screens) {
      const frame = figma.createFrame();
      frames[screen.id] = frame;
      page.appendChild(frame);
      frame.name = screen.name;
      frame.fills = paints(screen.fill || '#ffffff');
      frame.clipsContent = true;
      if (screen.layout) applyLayout(frame, screen.layout);
      for (const child of screen.children || []) build(child, frame, Boolean(screen.layout), fonts, links);
      if (screen.layout) {
        frame.layoutSizingHorizontal = 'FIXED';
        frame.layoutSizingVertical = 'FIXED';
      }
      frame.resize(screen.width, screen.height);
      frame.x = x;
      frame.y = 0;
      x += screen.width + GAP;
    }
    for (const [node, target] of links) {
      if (!frames[target]) continue; // a screen that was never made
      await node.setReactionsAsync([{
        trigger: { type: 'ON_CLICK' },
        actions: [{
          type: 'NODE',
          destinationId: frames[target].id,
          navigation: 'NAVIGATE',
          transition: null,
        }],
      }]);
    }
    page.flowStartingPoints = page.flowStartingPoints.concat([
      { nodeId: frames[design.screens[0].id].id, name: design.name },
    ]);
    const screens = [];
    for (const screen of design.screens) {
      const scale = Math.min(1, MAX_PICTURE_SIDE / Math.max(screen.width, screen.height));
      const bytes = await frames[screen.id].exportAsync({
        format: 'PNG',
        constraint: { type: 'SCALE', value: scale },
      });
      screens.push({
        id: screen.id,
        name: screen.name,
        nodeId: frames[screen.id].id,
        png: figma.base64Encode(bytes),
      });
    }
    figma.viewport.scrollAndZoomIntoView(design.screens.map((screen) => frames[screen.id]));
    return { revision: design.revision, screens };
  } catch (error) {
    // Leave no half-drawn prototype behind.
    for (const id of Object.keys(frames)) frames[id].remove();
    throw error;
  }
}
