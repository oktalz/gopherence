// Editor state. One slide loaded at a time — proves per-slide independence.
const state = {
  deck: null,
  slideIDs: [],
  slideTitles: {},
  slideVis: {},         // id -> 'hidden' | 'printOnly' | 'viewOnly'; absent = shown everywhere
  slideTemplates: {},   // id -> true when slide is marked "template for new"
  thumbHTML: {},        // id -> server-rendered html (for thumbs)
  currentID: null,
  currentSlide: null,
  // The on-disk version we last synced with for the current slide. This is
  // the value we send as If-Match on save. We keep it separate from
  // currentSlide.version because the slide content can come from an undo
  // snapshot (which carries an old version) while our actual sync point is
  // the most recent server response we've seen.
  currentSlideVersion: 0,
  selectedElID: null,         // primary (last-clicked) selection — drives inspector
  selectedIDs: new Set(),     // full multi-selection (always contains selectedElID)
  scale: 1,             // editor canvas scale
  dirty: false,
  saveTimer: null,
  history: { stack: [], cursor: -1 }, // per-slide undo stack; reset on slide select
  clipboard: null,      // last-copied element (in-process)
  showEndState: localStorage.getItem('slides.showEndState') === '1', // view-only: render elements at their post-action state
  activeContainerID: null, // when set, click/drag operates on this container's children
  // While a table cell is the active cell, the inspector swaps to per-cell
  // controls (markdown textarea + alignment + colors + font). Set by
  // double-click on a cell, cleared by click outside the table or Esc.
  activeCell: null, // { tableID, row, col }
  // When entered into a container-mode cell (so child elements are picked
  // and dragged individually), this points at it. Mirrors activeContainerID
  // but for table cells; mutually exclusive with it.
  activeContainerCell: null, // { tableID, row, col }
};

// editorCurrentVisibleIndex returns the 1-based index of the currently-
// selected slide among VISIBLE slides (hidden slides skipped), matching
// what the viewer's #N fragment expects. When the current slide is hidden,
// falls back to the nearest visible slide BEFORE it; if none precedes,
// the nearest visible slide AFTER it. Returns 0 only when there is no
// current slide or no visible slides at all. Used by the toolbar's View
// link to deep-link into the slide the author is editing.
window.editorCurrentVisibleIndex = function () {
  const id = state.currentID;
  if (!id || !Array.isArray(state.slideIDs)) return 0;
  let n = 0;            // visible slides counted so far
  let lastVisible = 0;  // most recent visible index we passed
  let seenCurrent = false;
  for (const sid of state.slideIDs) {
    if (sid === id) {
      if (!slideHiddenInView(sid)) { n++; return n; }
      // Current slide is hidden — prefer the previous visible slide.
      if (lastVisible > 0) return lastVisible;
      seenCurrent = true; // fall through to pick the next visible one
      continue;
    }
    if (slideHiddenInView(sid)) continue;
    n++;
    lastVisible = n;
    if (seenCurrent) return n; // first visible slide after a hidden current
  }
  return lastVisible; // 0 if the deck has no visible slides
};

// ---------- Font-size helpers ----------

// DEFAULT_THEME_FONT_SIZE mirrors model.DefaultThemeFontSize. Used as the
// final fallback for plain text/url elements when neither the element nor
// the deck theme specifies a font size.
const DEFAULT_THEME_FONT_SIZE = '64px';

// themeFontSize returns the cascade for plain text-like elements:
// element override > deck theme > built-in default.
function themeFontSize(elFontSize) {
  if (elFontSize) return elFontSize;
  const t = state.deck && state.deck.theme;
  if (t && t.fontSize) return t.fontSize;
  return DEFAULT_THEME_FONT_SIZE;
}

// DEFAULT_TERMINAL_FONT mirrors model.DefaultTerminalFontFamily — the built-in
// monospace stack for terminals when neither the element nor the deck theme
// sets one. Liberation Mono is embedded (ui/static/fonts.css) so it renders
// identically in editor, viewer and export.
const DEFAULT_TERMINAL_FONT = '"Liberation Mono", ui-monospace, SFMono-Regular, Menlo, monospace';

// terminalFontFamily / terminalFontSize return the deck cascade for terminal
// elements, mirroring model.TerminalFontFamily / model.TerminalFontSize:
// element override > deck theme terminal default > built-in default. Size keeps
// the deck text-size tier below the terminal default for backward-compat.
function terminalFontFamily(elFontFamily) {
  if (elFontFamily) return elFontFamily;
  const t = state.deck && state.deck.theme;
  if (t && t.terminalFontFamily) return t.terminalFontFamily;
  return DEFAULT_TERMINAL_FONT;
}
function terminalFontSize(elFontSize) {
  if (elFontSize) return elFontSize;
  const t = state.deck && state.deck.theme;
  if (t && t.terminalFontSize) return t.terminalFontSize;
  if (t && t.fontSize) return t.fontSize;
  return DEFAULT_THEME_FONT_SIZE;
}

// normalizeFontSize coerces a user-typed value to a CSS length. Bare numbers
// (e.g. "64", "64.5") become "64px". Values that already carry a CSS unit
// (px, rem, em, %, vmin, vmax, vh, vw, ch, ex, pt, pc, in, cm, mm) or are
// blank are returned unchanged. Whitespace is trimmed.
function normalizeFontSize(s) {
  if (s == null) return '';
  s = String(s).trim();
  if (!s) return '';
  if (/^[\d.]+$/.test(s)) return s + 'px';
  return s;
}

// stepFontSize nudges a font-size value up or down (dir = +1 / -1), keeping
// whatever unit the value already carries. Step is unit-aware: 2px, 0.125 for
// rem/em, 1 otherwise. A blank/non-numeric value seeds from the theme default
// so the first click produces a concrete size.
function stepFontSize(s, dir) {
  s = normalizeFontSize(String(s == null ? '' : s).trim());
  const m = s.match(/^(-?[\d.]+)(.*)$/);
  let num, unit;
  if (m) { num = parseFloat(m[1]); unit = (m[2] || 'px').trim() || 'px'; }
  else { num = parseFloat(themeFontSize('')) || 64; unit = 'px'; }
  const step = unit === 'px' ? 2 : (unit === 'rem' || unit === 'em' ? 0.125 : 1);
  num = Math.max(0, +(num + dir * step).toFixed(3));
  return num + unit;
}

// fontSizeInputHTML renders a font-size text field flanked by − / + stepper
// buttons. Pair it with wireFontSizeInput(id, ...), which wires the buttons by
// the `${id}-dec` / `${id}-inc` convention.
function fontSizeInputHTML(id, value, placeholder) {
  return `<div class="stepper">`
    + `<button type="button" class="stepper-btn" id="${id}-dec" title="Smaller" tabindex="-1">−</button>`
    + `<input type="text" id="${id}" value="${escAttr(value || '')}" placeholder="${escAttr(placeholder || '')}">`
    + `<button type="button" class="stepper-btn" id="${id}-inc" title="Larger" tabindex="-1">+</button>`
    + `</div>`;
}

// numStepperHTML renders a <input type=number> flanked by − / + buttons. Wire
// it with wireNumSteppers(), which drives the buttons by stepping the input and
// re-dispatching its native 'input' event — so the field's existing oninput
// handler (lock-ratio, padding-link, etc.) runs unchanged. `opts` may carry
// `step` and `min`, mirrored onto the input.
function numStepperHTML(id, value, opts = {}) {
  const attrs = [`type="number"`, `id="${id}"`, `value="${escAttr(String(value))}"`];
  if (opts.step != null) attrs.push(`step="${opts.step}"`);
  if (opts.min != null)  attrs.push(`min="${opts.min}"`);
  return `<div class="stepper">`
    + `<button type="button" class="stepper-btn" id="${id}-dec" title="Decrease" tabindex="-1">−</button>`
    + `<input ${attrs.join(' ')}>`
    + `<button type="button" class="stepper-btn" id="${id}-inc" title="Increase" tabindex="-1">+</button>`
    + `</div>`;
}

// wireNumSteppers wires the − / + buttons of every numeric stepper under `root`
// (default: document). Each click nudges the input by its `step` (default 1),
// clamps to `min` when set, then fires a bubbling 'input' event so whatever
// handler the field already has does the real work. Float drift is avoided by
// rounding to the step's decimal places.
function wireNumSteppers(root) {
  (root || document).querySelectorAll('.stepper input[type=number]').forEach(inp => {
    const dec = $(inp.id + '-dec'), inc = $(inp.id + '-inc');
    if (!dec && !inc) return;
    const step = parseFloat(inp.step) || 1;
    const hasMin = inp.min !== '' && inp.min != null;
    const min = parseFloat(inp.min);
    const dp = (String(step).split('.')[1] || '').length;
    const bump = dir => {
      let v = (parseFloat(inp.value) || 0) + dir * step;
      v = +v.toFixed(dp);
      if (hasMin && v < min) v = min;
      inp.value = String(v);
      inp.dispatchEvent(new Event('input', { bubbles: true }));
    };
    if (dec) dec.onclick = () => bump(-1);
    if (inc) inc.onclick = () => bump(1);
  });
}

// wireFontSizeInput attaches input + change handlers to a font-size field so
// the user can type either "64" or "64px" and the persisted value always
// includes a unit. `setter(normalizedValue)` is called on every input event;
// the input value is rewritten on blur once the user has stopped typing. If the
// field was rendered via fontSizeInputHTML, the − / + buttons are wired too.
function wireFontSizeInput(id, setter) {
  const inp = $(id);
  if (!inp) return;
  inp.oninput = () => {
    setter(normalizeFontSize(inp.value));
  };
  inp.onchange = () => {
    const v = normalizeFontSize(inp.value);
    if (v !== inp.value) inp.value = v;
    setter(v);
  };
  const bump = dir => {
    const v = stepFontSize(inp.value, dir);
    inp.value = v;
    setter(v);
  };
  const dec = $(id + '-dec'), inc = $(id + '-inc');
  if (dec) dec.onclick = () => bump(-1);
  if (inc) inc.onclick = () => bump(1);
}

// ---------- Container helpers ----------

// findContainer returns the live container element by id, or null. Walks slide
// root only — containers don't nest.
function findContainer(id) {
  if (!id) return null;
  const sl = state.currentSlide;
  if (!sl) return null;
  const c = sl.elements.find(e => e.id === id && e.type === 'container');
  return c || null;
}

// containerChildren returns a live reference to a container element's children
// array, creating it if missing. Mutating the returned array mutates the model.
function containerChildren(c) {
  if (!c) return null;
  if (!c.content) c.content = { children: [] };
  if (!Array.isArray(c.content.children)) c.content.children = [];
  return c.content.children;
}

// tableContainerCells iterates every container-mode cell of a table element
// and yields { row, col, cell, elements } where `elements` is a live array.
// Used by walk helpers to reach into table cells without each call site
// re-implementing the lookup.
function tableContainerCells(tableEl) {
  const out = [];
  if (!tableEl || tableEl.type !== 'table') return out;
  const rows = tableEl.content?.rows;
  if (!Array.isArray(rows)) return out;
  rows.forEach((row, ri) => {
    if (!Array.isArray(row?.cells)) return;
    row.cells.forEach((cell, ci) => {
      if (!cell || cell.mode !== 'container') return;
      if (!Array.isArray(cell.elements)) cell.elements = [];
      out.push({ row: ri, col: ci, cell, elements: cell.elements });
    });
  });
  return out;
}

// findContainerCell locates a specific container-mode cell by (tableID, row,
// col). Returns { tableEl, row, col, cell, elements } or null.
function findContainerCell(ref) {
  if (!ref) return null;
  const sl = state.currentSlide;
  if (!sl) return null;
  const tableEl = sl.elements.find(e => e.id === ref.tableID && e.type === 'table');
  if (!tableEl) return null;
  const cell = tableEl.content?.rows?.[ref.row]?.cells?.[ref.col];
  if (!cell || cell.mode !== 'container') return null;
  if (!Array.isArray(cell.elements)) cell.elements = [];
  return { tableEl, row: ref.row, col: ref.col, cell, elements: cell.elements };
}

// cellRectInCanvas reads the DOM to discover a cell's rendered position and
// size in canvas-coordinate space (pre-scale). Returns null if the table or
// cell isn't in the DOM yet (e.g. between renders). Children of container
// cells use this to translate cell-local positions to canvas-absolute coords.
function cellRectInCanvas(tableID, ri, ci) {
  const scaler = document.getElementById('canvas-scaler');
  if (!scaler) return null;
  const sel = `[data-id="${CSS.escape(tableID)}"] td[data-row="${ri}"][data-col="${ci}"], [data-id="${CSS.escape(tableID)}"] th[data-row="${ri}"][data-col="${ci}"]`;
  const td = scaler.querySelector(sel);
  if (!td) return null;
  const sRect = scaler.getBoundingClientRect();
  const tRect = td.getBoundingClientRect();
  const s = state.scale || 1;
  return {
    x: (tRect.left - sRect.left) / s,
    y: (tRect.top - sRect.top) / s,
    w: tRect.width / s,
    h: tRect.height / s,
  };
}

// findElementAndOwner walks the slide and returns { el, owner, container,
// cellRef }. `owner` is the live array containing `el`. The element's parent
// is encoded in exactly one of `container` (the parent Container element) or
// `cellRef` ({ tableID, row, col } when the parent is a container-mode cell).
// Slide-root elements have both null.
function findElementAndOwner(id) {
  const sl = state.currentSlide;
  if (!sl || !id) return null;
  for (const e of sl.elements) {
    if (e.id === id) return { el: e, owner: sl.elements, container: null, cellRef: null };
    if (e.type === 'container') {
      const kids = containerChildren(e);
      const ch = kids.find(k => k.id === id);
      if (ch) return { el: ch, owner: kids, container: e, cellRef: null };
    }
    if (e.type === 'table') {
      for (const cc of tableContainerCells(e)) {
        const ch = cc.elements.find(k => k.id === id);
        if (ch) {
          return {
            el: ch,
            owner: cc.elements,
            container: null,
            cellRef: { tableID: e.id, row: cc.row, col: cc.col },
          };
        }
      }
    }
  }
  return null;
}

// elementContainer returns the parent container of `id`, or null if at root.
function elementContainer(id) {
  const r = findElementAndOwner(id);
  return r ? r.container : null;
}

// targetCollection returns the array a newly-added element should be
// appended to: the active container-cell's elements when entered, the
// active container's children otherwise, or the slide root.
function targetCollection() {
  const sl = state.currentSlide;
  const acc = findContainerCell(state.activeContainerCell);
  if (acc) return acc.elements;
  const ac = findContainer(state.activeContainerID);
  if (ac) return containerChildren(ac);
  return sl.elements;
}

// removeElementsByID removes every element whose id is in `ids` from the
// slide root, from every container's children, and from every container
// cell's elements. In-place.
function removeElementsByID(ids) {
  const sl = state.currentSlide;
  if (!sl || !ids || !ids.size) return;
  sl.elements = sl.elements.filter(x => !ids.has(x.id));
  for (const e of sl.elements) {
    if (e.type === 'container') {
      const kids = containerChildren(e);
      const kept = kids.filter(k => !ids.has(k.id));
      if (kept.length !== kids.length) e.content.children = kept;
    } else if (e.type === 'table') {
      for (const cc of tableContainerCells(e)) {
        const kept = cc.elements.filter(k => !ids.has(k.id));
        if (kept.length !== cc.elements.length) cc.cell.elements = kept;
      }
    }
  }
}

// allElements yields every editable element on the slide: slide-root,
// container children, and container-cell children. Each entry includes
// `container` (when nested in a Container element) and `cellRef` (when
// nested in a container-mode table cell) — at most one is set.
function allElements() {
  const sl = state.currentSlide;
  const out = [];
  if (!sl) return out;
  for (const e of sl.elements) {
    out.push({ el: e, container: null, cellRef: null });
    if (e.type === 'container') {
      for (const ch of containerChildren(e)) {
        if (ch.type === 'container') continue;
        out.push({ el: ch, container: e, cellRef: null });
      }
    } else if (e.type === 'table') {
      for (const cc of tableContainerCells(e)) {
        for (const ch of cc.elements) {
          if (ch.type === 'container' || ch.type === 'table') continue;
          out.push({
            el: ch,
            container: null,
            cellRef: { tableID: e.id, row: cc.row, col: cc.col },
          });
        }
      }
    }
  }
  return out;
}

// absPos returns an element's position in canvas-absolute coords. Adds the
// parent's top-left when the element lives inside a Container, or the live
// rendered cell rect's origin when it lives inside a container-mode cell.
function absPos(el) {
  const r = findElementAndOwner(el.id);
  const p = visiblePos(el);
  if (!r) return p;
  if (r.container) {
    const cp = visiblePos(r.container);
    return { x: cp.x + p.x, y: cp.y + p.y };
  }
  if (r.cellRef) {
    const rect = cellRectInCanvas(r.cellRef.tableID, r.cellRef.row, r.cellRef.col);
    if (rect) return { x: rect.x + p.x, y: rect.y + p.y };
    return p;
  }
  return p;
}

// parentOriginInCanvas returns the canvas-absolute top-left of an element's
// parent (Container or container cell), or {0,0} when at slide root. Used by
// handle/snap math to translate cell-local positions into canvas coords.
function parentOriginInCanvas(ownerInfo) {
  if (!ownerInfo) return { x: 0, y: 0 };
  if (ownerInfo.container) return visiblePos(ownerInfo.container);
  if (ownerInfo.cellRef) {
    const rect = cellRectInCanvas(ownerInfo.cellRef.tableID, ownerInfo.cellRef.row, ownerInfo.cellRef.col);
    if (rect) return { x: rect.x, y: rect.y };
  }
  return { x: 0, y: 0 };
}

const HISTORY_MAX = 100;
const SNAP_DIST = 8;  // canvas-px tolerance for snap

// ---------- History ----------

// updateHistoryButtons enables the toolbar undo/redo buttons only when there's
// actually something to undo (cursor past the base snapshot) or redo (cursor
// behind the top of the stack). Called from every history-state change.
function updateHistoryButtons() {
  const h = state.history;
  const undoBtn = $('btn-undo'), redoBtn = $('btn-redo');
  const canUndo = !!state.currentSlide && !!h && h.cursor > 0;
  const canRedo = !!state.currentSlide && !!h && h.cursor < h.stack.length - 1;
  if (undoBtn) undoBtn.disabled = !canUndo;
  if (redoBtn) redoBtn.disabled = !canRedo;
}

function pushHistory() {
  if (!state.currentSlide) return;
  const snap = JSON.stringify(state.currentSlide);
  const h = state.history;
  // truncate any redo branch
  h.stack = h.stack.slice(0, h.cursor + 1);
  // de-dup if identical to top
  if (h.stack.length && h.stack[h.stack.length - 1] === snap) return;
  h.stack.push(snap);
  if (h.stack.length > HISTORY_MAX) h.stack.shift();
  h.cursor = h.stack.length - 1;
  updateHistoryButtons();
}

function popHistoryIfUnchanged() {
  // Called after a no-op drag. Drop the snapshot we pushed at startDrag.
  const h = state.history;
  if (h.cursor === h.stack.length - 1 && h.stack.length > 0) {
    h.stack.pop();
    h.cursor = h.stack.length - 1;
  }
  updateHistoryButtons();
}

function commitDirty() {
  // Flush any pending coalesced canvas rebuild so the gesture's final frame is
  // applied before we snapshot/clean up.
  flushRenderCanvasRAF();
  // After a mutating operation: snapshot the new state and mark dirty.
  if (!state.currentSlide) return;
  const snap = JSON.stringify(state.currentSlide);
  const h = state.history;
  if (!h.stack.length || h.stack[h.cursor] !== snap) {
    h.stack = h.stack.slice(0, h.cursor + 1);
    h.stack.push(snap);
    if (h.stack.length > HISTORY_MAX) h.stack.shift();
    h.cursor = h.stack.length - 1;
  }
  markDirty();
  updateHistoryButtons();
}

function resetHistoryToCurrent() {
  state.history = { stack: [JSON.stringify(state.currentSlide)], cursor: 0 };
  updateHistoryButtons();
}

function undo() {
  const h = state.history;
  if (h.cursor <= 0) return;
  h.cursor -= 1;
  applyHistorySnapshot(h.stack[h.cursor]);
  updateHistoryButtons();
}

function redo() {
  const h = state.history;
  if (h.cursor >= h.stack.length - 1) return;
  h.cursor += 1;
  applyHistorySnapshot(h.stack[h.cursor]);
  updateHistoryButtons();
}

function applyHistorySnapshot(snap) {
  state.currentSlide = JSON.parse(snap);
  // Drop selections that no longer reference live elements anywhere
  // (slide root, containers, or container-mode cells).
  const ids = new Set();
  for (const e of state.currentSlide.elements) {
    ids.add(e.id);
    if (e.type === 'container') {
      for (const k of containerChildren(e)) ids.add(k.id);
    } else if (e.type === 'table') {
      for (const cc of tableContainerCells(e)) {
        for (const k of cc.elements) ids.add(k.id);
      }
    }
  }
  state.selectedIDs = new Set([...state.selectedIDs].filter(id => ids.has(id)));
  if (!ids.has(state.selectedElID)) {
    state.selectedElID = state.selectedIDs.size ? [...state.selectedIDs][0] : null;
  }
  if (state.activeContainerID && !findContainer(state.activeContainerID)) {
    state.activeContainerID = null;
  }
  if (state.activeContainerCell && !findContainerCell(state.activeContainerCell)) {
    state.activeContainerCell = null;
  }
  if (state.activeCell) {
    const t = state.currentSlide.elements.find(e => e.id === state.activeCell.tableID);
    const valid = t && t.type === 'table' &&
      t.content?.rows?.[state.activeCell.row]?.cells?.[state.activeCell.col];
    if (!valid) state.activeCell = null;
  }
  markDirty();
  renderCanvas();
  renderInspector();
}

const $ = id => document.getElementById(id);

// ---------- Asset path helpers ----------
//
// Slide JSON stores asset paths in their bare assets-relative form:
//   `pics/logo.png`, `code/main.go`.
// The renderer prepends `/assets/` when it emits HTML, and `/api/file`
// strips a leading `assets/` if present. So the canonical on-disk shape
// is bare. These helpers normalize what the picker / upload / inspector
// hands us before we store it on an element.
//
// External references (`http://`, `https://`, `data:`) and absolute
// paths starting with `/` are passed through unchanged — authors keep
// the escape hatch when they want to point at a CDN or root-served URL.
function stripAssetPrefix(p) {
  if (!p) return '';
  if (/^(https?:|data:)/i.test(p)) return p;
  if (p.startsWith('/') && !p.startsWith('/assets/')) return p;
  return p.replace(/^\/?assets\//, '').replace(/^\//, '');
}

// assetDisplayURL maps a stored path back to the URL the browser uses to
// fetch the asset for the editor canvas preview. Mirrors what the
// server renderer does at HTML emit time.
function assetDisplayURL(p) {
  if (!p) return '';
  if (/^(https?:|data:)/i.test(p)) return p;
  if (p.startsWith('/')) return p;
  return '/assets/' + p;
}

// ---------- API ----------

async function uploadFile(file, targetPath = '') {
  const fd = new FormData();
  fd.append('file', file);
  if (targetPath) fd.append('path', targetPath);
  const res = await (window.SlidesAuth ? SlidesAuth.authedFetch : fetch)('/api/upload', { method: 'POST', body: fd });
  if (!res.ok) { console.warn('upload failed', await res.text()); return null; }
  const j = await res.json();
  return j.path;
}

// ---------- Asset picker modal ----------
//
// openAssetPicker({mode, source}) — mode: 'pick' returns a path string or null;
// mode: 'manage' resolves to null (browser only). Single instance, the modal
// element lives in editor.html.
//
// `source` abstracts where the listing comes from so the same modal serves both
// the deck's curated assets/ dir (default, fully manageable) and the read-only
// tmp/context dirs that back dynamic code elements. A source supplies:
//   list()              → async, returns [{ name, path, isImage }] (dirs end "/")
//   previewURL(item)    → image src for the tile, or null for a type icon
//   resolveValue(item)  → the string a pick resolves to
//   manage              → show upload / new-folder / rename / delete affordances
//   pickTitle, emptyMsg → modal title (pick mode) and empty-grid text
const ASSETS_SOURCE = {
  manage: true,
  pickTitle: 'Pick an asset',
  emptyMsg: 'No assets yet — upload one above or drop files here.',
  list: () => fetch('/api/assets').then(r => r.json()),
  previewURL: a => a.isImage ? '/' + a.path : null,
  resolveValue: a => '/' + a.path,
};

// tmpFileSource builds a read-only picker source over one of the tmp/context
// listing endpoints. The endpoints return entries keyed by `name` only; we
// mirror it into `path` so the grid's selection/identity logic (shared with
// assets) keeps working. Picks resolve to the bare relative path, which is
// exactly what a code element's `file` field expects in tmp/context mode.
function tmpFileSource(listFn, label) {
  return {
    manage: false,
    pickTitle: 'Pick a file from ' + label,
    emptyMsg: 'Nothing here yet — run the terminal first, then browse its output.',
    list: async () => (await listFn()).map(f => ({ ...f, path: f.name })),
    previewURL: () => null,   // tmp files aren't served statically; show an icon
    resolveValue: f => f.name,
  };
}

const assetPicker = {
  open: false,
  mode: 'manage',
  accept: null,           // 'image' to filter to images; null = all
  selected: null,         // currently-highlighted item path (identity)
  selectedItem: null,     // the highlighted item object (for resolveValue)
  resolve: null,
  assets: [],
  currentPath: '',
  source: ASSETS_SOURCE,
};

function openAssetPicker({ mode = 'pick', accept = null, source = ASSETS_SOURCE } = {}) {
  return new Promise(resolve => {
    assetPicker.open = true;
    assetPicker.mode = mode;
    assetPicker.accept = accept;
    assetPicker.selected = null;
    assetPicker.selectedItem = null;
    assetPicker.resolve = resolve;
    assetPicker.source = source;
    assetPicker.currentPath = '';   // reset navigation; sources don't share trees
    $('asset-modal').hidden = false;
    $('asset-modal-title').textContent = mode === 'pick' ? (source.pickTitle || 'Pick an asset') : 'Assets';
    $('asset-pick').hidden = mode !== 'pick';
    $('asset-pick').disabled = true;
    $('asset-cancel').textContent = mode === 'pick' ? 'Cancel' : 'Close';
    // Management affordances only make sense for the writable assets dir.
    $('asset-new-folder').style.display = source.manage ? '' : 'none';
    $('asset-folder-form').style.display = 'none';   // in case it was left open
    const up = $('asset-upload-btn');
    if (up) up.style.display = source.manage ? '' : 'none';
    refreshAssets();
  });
}

function closeAssetPicker(result) {
  if (!assetPicker.open) return;
  assetPicker.open = false;
  $('asset-modal').hidden = true;
  if (assetPicker.resolve) assetPicker.resolve(result);
  assetPicker.resolve = null;
}

async function refreshAssets() {
  let list;
  try {
    list = await assetPicker.source.list();
  } catch (_) {
    list = [];
  }
  assetPicker.assets = assetPicker.accept === 'image' ? list.filter(a => a.isImage) : list;
  renderAssetGrid();
}

function renderAssetGrid() {
  const grid = $('asset-grid');
  const count = $('asset-count');
  grid.innerHTML = '';

  const prefix = assetPicker.currentPath ? assetPicker.currentPath + '/' : '';
  const folders = new Set();
  const files = [];

  for (const a of assetPicker.assets) {
    if (!a.name.startsWith(prefix)) continue;
    const rem = a.name.substring(prefix.length);
    if (rem === '') continue;
    const slashIdx = rem.indexOf('/');
    if (slashIdx !== -1) {
      folders.add(rem.substring(0, slashIdx));
    } else {
      files.push(a);
    }
  }

  if (assetPicker.assets.length === 0) {
    grid.innerHTML = `<div class="empty-msg">${escHTML(assetPicker.source.emptyMsg || 'Nothing here.')}</div>`;
    count.textContent = '';
    return;
  }

  count.textContent = `${assetPicker.assets.length} item${assetPicker.assets.length === 1 ? '' : 's'} total`;

  if (assetPicker.currentPath) {
    const upTile = document.createElement('div');
    upTile.className = 'asset-tile';
    upTile.style.cursor = 'pointer';
    upTile.innerHTML = '<div class="file-icon" style="background:#555;font-size:24px;">📁</div><div class="name">.. (Up)</div>';
    upTile.onclick = () => {
      const parts = assetPicker.currentPath.split('/');
      parts.pop();
      assetPicker.currentPath = parts.join('/');
      renderAssetGrid();
    };
    grid.appendChild(upTile);
  }

  for (const f of Array.from(folders).sort()) {
    const tile = document.createElement('div');
    tile.className = 'asset-tile';
    tile.style.cursor = 'pointer';
    tile.innerHTML = `<div class="file-icon" style="background:#666;font-size:24px;">📁</div><div class="name">${f}</div>`;
    tile.onclick = () => {
      assetPicker.currentPath = prefix + f;
      renderAssetGrid();
    };
    grid.appendChild(tile);
  }

  for (const a of files) {
    const tile = document.createElement('div');
    tile.className = 'asset-tile' + (assetPicker.selected === a.path ? ' selected' : '');
    tile.dataset.path = a.path;
    const preview = assetPicker.source.previewURL(a);
    if (preview) {
      const img = document.createElement('img');
      img.src = preview;
      img.alt = a.name.substring(prefix.length);
      img.loading = 'lazy';
      tile.appendChild(img);
    } else {
      const ic = document.createElement('div');
      ic.className = 'file-icon';
      ic.textContent = (a.name.split('.').pop() || '?').toUpperCase().slice(0, 4);
      tile.appendChild(ic);
    }
    const nm = document.createElement('div');
    nm.className = 'name';
    nm.textContent = a.name.substring(prefix.length);
    tile.appendChild(nm);

    if (assetPicker.source.manage) {
      const ren = document.createElement('button');
      ren.className = 'rename';
      ren.title = 'Rename';
      ren.textContent = '✎';
      ren.onclick = e => { e.stopPropagation(); startRenameAsset(a); };
      tile.appendChild(ren);

      const del = document.createElement('button');
      del.className = 'delete';
      del.title = 'Delete';
      del.textContent = '×';
      del.onclick = async e => {
        e.stopPropagation();
        await deleteAsset(a);
      };
      tile.appendChild(del);
    }

    tile.onclick = () => {
      assetPicker.selected = a.path;
      assetPicker.selectedItem = a;
      $('asset-pick').disabled = assetPicker.mode !== 'pick';
      renderAssetGrid();
    };
    if (assetPicker.mode === 'pick') {
      tile.ondblclick = () => closeAssetPicker(assetPicker.source.resolveValue(a));
    }
    grid.appendChild(tile);
  }
}

// Per-tab origin ID, attached as X-Slides-Origin to every write so the
// deck-events stream lets us suppress echoes of our own mutations.
const SLIDES_ORIGIN = 'ed-' + Math.random().toString(36).slice(2, 10) +
                       '-' + Date.now().toString(36);

// In --no-admin mode there's no real auth and the server has no way to know
// who's editing. To make presence avatars meaningful we ask the user once,
// persist the answer in localStorage, and attach it to every request as
// X-Slides-Username (and ?username= on SSE URLs since EventSource can't set
// headers). The whole module is a no-op when --no-admin isn't on.
const NoAdmin = {
  ready: false,
  active: false,    // true ⇒ no-admin mode, send X-Slides-Username
  username: '',
  // ensure() resolves once we've decided whether to prompt and stored the
  // name. Safe to call repeatedly; subsequent calls return the cached value.
  _promise: null,
  ensure() {
    if (this._promise) return this._promise;
    this._promise = (async () => {
      try {
        const r = await fetch('/api/passcode/status');
        if (!r.ok) { this.ready = true; return; }
        const j = await r.json();
        if (!j.noAdmin) { this.ready = true; return; }
        this.active = true;
        // Migrate any pre-email value if present: if it's not a valid email
        // we'll re-prompt rather than carry an unusable string forward.
        let email = (localStorage.getItem('slides.email') || '').trim().toLowerCase();
        if (!/^\S+@\S+\.\S+$/.test(email)) {
          email = await askEmailModal(email);
        }
        localStorage.setItem('slides.email', email);
        this.username = email;
      } catch {
        // Network blip — leave NoAdmin off; presence will fall back to
        // "anonymous" until the next page load.
      } finally {
        this.ready = true;
      }
    })();
    return this._promise;
  },
  // urlWithName returns `url` with ?username=<name> appended when no-admin
  // is active. Used for SSE endpoints.
  urlWithName(url) {
    if (!this.active || !this.username) return url;
    const sep = url.includes('?') ? '&' : '?';
    return url + sep + 'username=' + encodeURIComponent(this.username);
  },
};

// parseConflictHeader decodes the compact X-Slides-Conflicts header into
// { el, fields, slides, deckFields } — each an array of strings (possibly
// empty). Returns null when no conflicts.
function parseConflictHeader(raw) {
  if (!raw) return null;
  const out = { el: [], fields: [], slides: [], deckFields: [] };
  for (const part of raw.split(';')) {
    const eq = part.indexOf('=');
    if (eq < 0) continue;
    const key = part.slice(0, eq).trim();
    const vals = part.slice(eq + 1).split(',').map(s => s.trim()).filter(Boolean);
    if (key in out) out[key] = vals;
  }
  const total = out.el.length + out.fields.length + out.slides.length + out.deckFields.length;
  return total ? out : null;
}

// Authed wrapper: every write/exec call goes through SlidesAuth.authedFetch so
// the bearer token is added and the unlock dialog pops on 401. Also tags the
// request with our origin id.
const af = (input, init = {}) => {
  const headers = new Headers(init.headers || {});
  headers.set('X-Slides-Origin', SLIDES_ORIGIN);
  if (NoAdmin.active && NoAdmin.username) {
    headers.set('X-Slides-Username', NoAdmin.username);
  }
  const next = { ...init, headers };
  return window.SlidesAuth ? SlidesAuth.authedFetch(input, next) : fetch(input, next);
};
// downloadExport hits an authed editor-gated export endpoint, then triggers a
// browser download of the returned blob. On a non-2xx we surface the server's
// message (e.g. "Chrome not installed") rather than failing blankly.
async function downloadExport(endpoint, btnId, label, fallbackName) {
  const btn = $(btnId);
  const prev = btn ? btn.textContent : '';
  if (btn) { btn.disabled = true; btn.textContent = label + '…'; }
  try {
    const r = await af(endpoint);
    if (!r.ok) {
      const msg = await r.text().catch(() => '');
      alert(label + ' export failed (' + r.status + ').\n\n' + (msg || 'See server logs.'));
      return;
    }
    const blob = await r.blob();
    const cd = r.headers.get('Content-Disposition') || '';
    const m = /filename="?([^"]+)"?/.exec(cd);
    const name = (m && m[1]) || fallbackName;
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  } catch (e) {
    alert(label + ' export failed: ' + (e && e.message || e));
  } finally {
    if (btn) { btn.disabled = false; btn.textContent = prev; }
  }
}

// openToolbarMenu opens a toolbar dropdown, flipping its list to the other
// side of the button when it would run past the window. Lists open to the
// right (insert pickers) or to the left (Present, Export, ⋯) by default, but
// a toolbar wrapped onto two rows can put any button near either edge.
function openToolbarMenu(m) {
  const list = m.querySelector('.add-menu-list, .export-menu-list');
  if (list) { list.style.left = ''; list.style.right = ''; }
  m.classList.add('open');
  if (!list) return;
  const r = list.getBoundingClientRect();
  if (r.left < 0) { list.style.left = '0'; list.style.right = 'auto'; }
  else if (r.right > innerWidth) { list.style.left = 'auto'; list.style.right = '0'; }
}

// toast shows a brief, non-blocking confirmation at the bottom of the screen
// (used for actions with no other visible result, e.g. "copied to clipboard").
let toastTimer = null;
function toast(msg) {
  let el = document.getElementById('editor-toast');
  if (!el) {
    el = document.createElement('div');
    el.id = 'editor-toast';
    el.className = 'editor-toast';
    document.body.appendChild(el);
  }
  el.textContent = msg;
  // Force reflow so re-triggering restarts the fade-in transition.
  void el.offsetWidth;
  el.classList.add('show');
  if (toastTimer) clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.classList.remove('show'); }, 1600);
}

// triggerDownload streams a client-built string to the browser as a file.
function triggerDownload(filename, text, mime) {
  const blob = new Blob([text], { type: mime || 'application/octet-stream' });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

function slugForFile(s) {
  return (s || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 60) || 'slide';
}

// slideForExport resolves a slide by id (the live current slide when it matches,
// otherwise fetched), stripped to a portable copy (no deck-specific version).
// Asset references are paths — exporting a slide doesn't carry its images/audio;
// those must be copied separately when moving between decks.
async function slideForExport(id) {
  let sl = (state.currentSlide && state.currentSlide.id === id) ? state.currentSlide : await api.slide(id);
  const clean = JSON.parse(JSON.stringify(sl));
  delete clean.version;
  return clean;
}

// exportSlideJSONById downloads any slide by id as a portable .slide.json file.
async function exportSlideJSONById(id) {
  try {
    const clean = await slideForExport(id);
    const name = slugForFile(clean.title || clean.id) + '.slide.json';
    triggerDownload(name, JSON.stringify(clean, null, 2), 'application/json');
  } catch (e) { alert('Could not read slide: ' + (e && e.message || e)); }
}

// exportSlideJSONClipboard copies a slide's portable JSON to the clipboard so it
// can be pasted into another deck (or anywhere) without a file round-trip.
async function exportSlideJSONClipboard(id) {
  let text;
  try { text = JSON.stringify(await slideForExport(id), null, 2); }
  catch (e) { alert('Could not read slide: ' + (e && e.message || e)); return; }
  try {
    await navigator.clipboard.writeText(text);
    toast('Slide JSON copied to clipboard');
  } catch (e) { alert('Could not copy to clipboard: ' + (e && e.message || e)); }
}

// visibleIndexOf returns the 1-based position of a slide among the *visible*
// (non-hidden) slides — the numbering the server's /print and export range use.
// Returns 0 when the id is unknown or the slide is hidden (no exportable page).
function visibleIndexOf(id) {
  let n = 0;
  for (const sid of state.slideIDs) {
    if (slideHiddenInPrint(sid)) continue;
    n++;
    if (sid === id) return n;
  }
  return 0;
}

// exportSlidePDFById / exportSlidePNGById render a single slide via the deck
// export endpoints, scoped to that slide's visible page with ?range=N.
function exportSlidePDFById(id) {
  const n = visibleIndexOf(id);
  if (!n) { alert('This slide is hidden, so it has no exportable page.'); return; }
  downloadExport('/api/export/pdf?range=' + n, 'btn-export', 'PDF', 'slide.pdf');
}
function exportSlidePNGById(id) {
  const n = visibleIndexOf(id);
  if (!n) { alert('This slide is hidden, so it has no exportable page.'); return; }
  downloadExport('/api/export/png?range=' + n, 'btn-export', 'PNG', 'slide.png');
}

// insertImportedSlide sanitizes a parsed slide object to a single new slide
// (fresh id, reset version, not a template) and inserts it after `afterId`
// (or the current slide). Shared by the file and clipboard import paths.
async function insertImportedSlide(body, afterId) {
  if (Array.isArray(body)) body = body[0];
  if (!body || typeof body !== 'object' || !Array.isArray(body.elements)) {
    alert('That does not look like a slide (no "elements" array).');
    return;
  }
  delete body.id;
  body.version = 0;
  body.template = false; // an imported copy isn't a template until you mark it
  try {
    const created = await api.newSlide(body, afterId || (state.currentSlide && state.currentSlide.id));
    await afterSlideCreate(created);
  } catch (e) {
    alert('Import failed: ' + (e && e.message || e));
  }
}

// importSlideJSONFile prompts for a .slide.json file and inserts it after `afterId`.
function importSlideJSONFile(afterId) {
  const input = document.createElement('input');
  input.type = 'file';
  input.accept = 'application/json,.json';
  input.onchange = async () => {
    const file = input.files && input.files[0];
    if (!file) return;
    let body;
    try { body = JSON.parse(await file.text()); }
    catch (e) { alert('Not valid JSON: ' + (e && e.message || e)); return; }
    await insertImportedSlide(body, afterId);
  };
  input.click();
}

// importSlideJSONClipboard reads slide JSON from the clipboard and inserts it
// after `afterId`. Pairs with exportSlideJSONClipboard.
async function importSlideJSONClipboard(afterId) {
  let text;
  try { text = await navigator.clipboard.readText(); }
  catch (e) { alert('Could not read clipboard: ' + (e && e.message || e)); return; }
  let body;
  try { body = JSON.parse(text); }
  catch (e) { alert('Clipboard does not contain valid JSON: ' + (e && e.message || e)); return; }
  await insertImportedSlide(body, afterId);
}

// currentVisibleIndex returns the 1-based position of the current slide among
// the *visible* (non-hidden) slides — the same numbering the server's /print
// and export range use. Returns 0 when there is no current slide or it's hidden
// (a hidden slide has no page in the export).
function currentVisibleIndex() {
  let n = 0;
  for (const id of state.slideIDs) {
    if (slideHiddenInPrint(id)) continue;
    n++;
    if (id === state.currentID) return n;
  }
  return 0;
}

// Export actions. All share the single toolbar "Export" button as their busy
// indicator (downloadExport disables it and swaps its label while running).
//   downloadPDF        — whole deck to PDF (server drives headless /print?for=pdf)
//   downloadPDFSlim    — same vector PDF (text selectable) with images
//                        recompressed server-side, much smaller
//   downloadPDFCompact — smallest: raster PDF, one JPEG per page, no text selection
//   downloadPDFRange   — full-fidelity PDF of only a user-supplied page range
//   downloadHTML       — self-contained, offline HTML bundle (.zip)
//   downloadPNG        — one PNG image per slide, zipped (server screenshots each)
//   downloadPNGCurrent — just the current slide as a PNG (single-slide zip)
//   downloadArchive    — the raw deck directory (.tar.gz), servable with --archive
const downloadPDF = () => downloadExport('/api/export/pdf', 'btn-export', 'PDF', 'gopherence.pdf');
const downloadPDFSlim = () => downloadExport('/api/export/pdf?slim=1', 'btn-export', 'PDF', 'gopherence-slim.pdf');
const downloadPDFCompact = () => downloadExport('/api/export/pdf?compact=1', 'btn-export', 'PDF', 'gopherence-compact.pdf');
const downloadHTML = () => downloadExport('/api/export/html', 'btn-export', 'HTML', 'gopherence.zip');
const downloadPNG = () => downloadExport('/api/export/png', 'btn-export', 'PNG', 'gopherence-png.zip');
const downloadArchive = () => downloadExport('/api/export/archive', 'btn-export', 'Archive', 'gopherence.tar.gz');
const downloadPDFRange = async () => {
  const spec = await askPageRange();
  if (spec === null) return; // cancelled
  const q = spec ? '?range=' + encodeURIComponent(spec) : '';
  downloadExport('/api/export/pdf' + q, 'btn-export', 'PDF', 'gopherence.pdf');
};
const downloadPNGCurrent = () => {
  const n = currentVisibleIndex();
  if (!n) {
    alert('No exportable current slide — it may be hidden, which leaves it out of the export.');
    return;
  }
  // Single slide comes back as a bare .png; the server's Content-Disposition
  // carries the real per-slide name, this is just the fallback.
  downloadExport('/api/export/png?range=' + n, 'btn-export', 'PNG', 'slide.png');
};

// clearAction POSTs an editor-gated "clear" endpoint, with the ⋯ menu button
// as its busy/feedback indicator. Destructive, so callers confirm first.
async function clearAction(endpoint, label) {
  const btn = $('btn-more');
  const prev = btn ? btn.textContent : '';
  if (btn) { btn.disabled = true; btn.textContent = 'Clearing…'; }
  let ok = false;
  try {
    const r = await af(endpoint, { method: 'POST' });
    if (!r.ok) {
      const msg = await r.text().catch(() => '');
      alert(label + ' clear failed (' + r.status + ').\n\n' + (msg || 'See server logs.'));
    } else {
      ok = true;
    }
  } catch (e) {
    alert(label + ' clear failed: ' + (e && e.message || e));
  } finally {
    if (btn) {
      btn.disabled = false;
      btn.textContent = ok ? 'Cleared ✓' : prev;
      if (ok) setTimeout(() => { btn.textContent = prev; }, 1200);
    }
  }
}
async function clearHistory() {
  if (!(await uiConfirm('Clear history',
    'Delete all retained version snapshots for this deck?\n\nThe on-disk undo/version history is lost. Your current slides and deck are not affected.',
    'Clear'))) return;
  await clearAction('/api/clear/history', 'History');
}
async function clearTerminalCache() {
  if (!(await uiConfirm('Clear terminal cache',
    'Delete saved terminal-run output for this deck?\n\nTerminals will show as "nothing has run yet" until run again.',
    'Clear'))) return;
  await clearAction('/api/clear/terminal-cache', 'Terminal cache');
}

const api = {
  file:        path     => fetch('/api/file?path=' + encodeURIComponent(path)).then(r => { if (!r.ok) throw new Error('not found'); return r.text(); }),
  terminalFile: (slideId, terminalElId, path) => fetch('/api/code/terminal-file?slideId=' + encodeURIComponent(slideId) + '&terminalElId=' + encodeURIComponent(terminalElId) + '&path=' + encodeURIComponent(path)).then(r => { if (!r.ok) throw new Error('not ready'); return r.text(); }),
  terminalFiles: (slideId, terminalElId) => fetch('/api/code/terminal-files?slideId=' + encodeURIComponent(slideId) + '&terminalElId=' + encodeURIComponent(terminalElId)).then(r => { if (!r.ok) throw new Error('not ready'); return r.json(); }),
  contextFiles: context => fetch('/api/code/context-files?context=' + encodeURIComponent(context)).then(r => { if (!r.ok) throw new Error('not ready'); return r.json(); }),
  deck:        ()       => fetch('/api/deck').then(r => r.json()),
  // putDeck / putSlide return { ok, status, body, conflicts }. With server-
  // side three-way merge in place, conflicts are surfaced via the
  // X-Slides-Conflicts header on a 200 response (body = merged state). The
  // older 409 path is kept for safety: if a server returns it, body is the
  // current server state and the caller can show a "keep mine / take theirs"
  // banner. 410 means the slide was deleted concurrently.
  putDeck:     (d, expectedVersion = 0) => {
    const headers = { 'Content-Type': 'application/json' };
    if (expectedVersion) headers['If-Match'] = String(expectedVersion);
    return af('/api/deck', { method: 'PUT', headers, body: JSON.stringify(d) })
      .then(async r => ({
        ok: r.ok,
        status: r.status,
        body: await r.json().catch(() => null),
        conflicts: parseConflictHeader(r.headers.get('X-Slides-Conflicts')),
      }));
  },
  slide:       id       => fetch('/api/slide?id=' + encodeURIComponent(id)).then(r => r.json()),
  putSlide:    (sl, expectedVersion = 0) => {
    const headers = { 'Content-Type': 'application/json' };
    if (expectedVersion) headers['If-Match'] = String(expectedVersion);
    return af('/api/slide?id=' + encodeURIComponent(sl.id), { method: 'PUT', headers, body: JSON.stringify(sl) })
      .then(async r => {
        // 410 Gone = slide deleted concurrently; bodyless.
        const body = r.status === 410 ? null : await r.json().catch(() => null);
        return {
          ok: r.ok,
          status: r.status,
          body,
          conflicts: parseConflictHeader(r.headers.get('X-Slides-Conflicts')),
        };
      });
  },
  newSlide:    (body, after) => af('/api/slide' + (after ? '?after=' + encodeURIComponent(after) : ''), { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}) }).then(r => r.json()),
  delSlide:    id       => af('/api/slide?id=' + encodeURIComponent(id), { method: 'DELETE' }),
  duplicate:   id       => af('/api/slide/duplicate?id=' + encodeURIComponent(id), { method: 'POST' }).then(r => r.json()),
  move:        (id, to) => af('/api/slide/move', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id, to }) }).then(r => r.json()),
  render:      id       => fetch('/api/slide/render?id=' + encodeURIComponent(id)).then(r => r.text()),
};

// ---------- Presence ----------
//
// Tracks who else is editing the deck and where they are. Heartbeats our own
// {slideId, selection} every few seconds; subscribes to a server-side SSE
// stream that fans out everyone's heartbeats. Each tab has its own session
// (SLIDES_ORIGIN reused as sessionId), so two tabs of the same user appear
// as two avatars but share a color.
const presence = {
  me: null,                       // { sessionId, username, color }
  users: new Map(),               // sessionId -> { sessionId, username, color, slideId, selection[], lastSeen }
  source: null,                   // SharedSSE unsubscribe fn for presence
  hbTimer: null,                  // debounced heartbeat scheduler
  hbInterval: null,               // periodic-keepalive interval id
};

// colorFromIdentity hashes an identity string (in this codebase: an email)
// into an HSL hex color. Deterministic so all of a user's tabs (and all
// observers) pick the same color without round-tripping through the server.
function colorFromIdentity(s) {
  let h = 0;
  for (let i = 0; i < s.length; i++) {
    h = (h * 31 + s.charCodeAt(i)) >>> 0;
  }
  const hue = h % 360;
  // Fixed S/L for legibility against both light & dark toolbar backgrounds.
  return hslToHex(hue, 65, 50);
}

// gravatarCache memoises sha256-of-email lookups since they're async and we
// re-render presence frequently. Key = lowercased trimmed email; value =
// fully-resolved Gravatar URL string. A null value marks "in flight" so
// concurrent renders don't double-fetch.
const gravatarCache = new Map();

// gravatarURL returns a Gravatar URL for the given email, or null if we
// haven't computed the SHA-256 yet (caller should fall back to the letter
// avatar and re-render once the promise lands). Uses ?d=mp so users without
// a Gravatar account still get a sensible silhouette image.
function gravatarURL(email) {
  if (!email || !email.includes('@')) return null;
  const key = email.trim().toLowerCase();
  if (gravatarCache.has(key)) return gravatarCache.get(key);
  // Mark in-flight; kick off the digest. crypto.subtle is unavailable on
  // insecure-origin contexts (e.g. http://192.168.x.x) — fall through to
  // null and the renderer will use the letter fallback forever, no error.
  gravatarCache.set(key, null);
  if (!window.crypto || !window.crypto.subtle) return null;
  const enc = new TextEncoder().encode(key);
  window.crypto.subtle.digest('SHA-256', enc).then(buf => {
    const hex = Array.from(new Uint8Array(buf))
      .map(b => b.toString(16).padStart(2, '0')).join('');
    const url = `https://www.gravatar.com/avatar/${hex}?s=48&d=mp`;
    gravatarCache.set(key, url);
    // Re-render presence so anyone who showed the letter fallback now picks
    // up the image. Cheap; runs once per unique email in the session.
    renderPresence();
  }).catch(() => { /* leave in-flight; letter fallback persists */ });
  return null;
}

// avatarLabel returns the human-facing name for a presence user: the admin's
// configured display name when set, otherwise the login username/email.
function avatarLabel(u) {
  return (u && (u.displayName || u.username)) || '?';
}

// avatarImageURL returns the image to layer over the letter fallback: the
// admin's explicit avatar when set (an http(s) URL or an assets/ path, both
// resolved to a fetchable URL the same way slide images are), otherwise the
// Gravatar derived from their email (which may be null until the SHA-256
// digest resolves).
function avatarImageURL(u) {
  if (u && u.image) {
    const p = u.image;
    // http(s)/data and root-absolute paths pass through; an `assets/…` value
    // (how admin stores avatars) maps to `/assets/…` — don't double-prefix it.
    if (/^(https?:|data:|\/)/i.test(p)) return p;
    return '/assets/' + p.replace(/^assets\//, '');
  }
  return gravatarURL(u && u.username);
}

function hslToHex(h, s, l) {
  s /= 100; l /= 100;
  const k = n => (n + h / 30) % 12;
  const a = s * Math.min(l, 1 - l);
  const f = n => {
    const c = l - a * Math.max(-1, Math.min(k(n) - 3, Math.min(9 - k(n), 1)));
    return Math.round(255 * c).toString(16).padStart(2, '0');
  };
  return '#' + f(0) + f(8) + f(4);
}

async function ensurePresence() {
  if (presence.me) return;
  try {
    const meRes = await af('/api/me');
    if (!meRes.ok) return;            // unauthenticated — silently skip
    const { username, displayName, image } = await meRes.json();
    presence.me = {
      sessionId: SLIDES_ORIGIN,
      username,
      displayName: displayName || '',
      image: image || '',
      color: colorFromIdentity(username),
    };
  } catch {
    return;
  }

  // Subscribe to the fan-out stream via the shared SSE multiplexer so all
  // same-origin tabs share one underlying connection. The leader builds the
  // URL via NoAdmin.urlWithName at the moment it opens the EventSource, so
  // username carries through. Cookie auth rides along automatically; in
  // no-admin mode the leader's chosen display name is what the server sees.
  presence.source = SharedSSE.subscribe('presence', 'presence', e => {
    let ev = null;
    try { ev = JSON.parse(e.data); } catch { return; }
    if (!ev || !ev.state || !ev.state.sessionId) return;
    if (ev.state.sessionId === presence.me.sessionId) return; // ignore our own echo
    // Viewer-page sessions (audience tabs, including editor-role users just
    // watching) aren't editing, so they get no avatar here; /admin still
    // lists them. Skip the repaint when nothing was removed — a big
    // audience heartbeats every 60s each.
    if (ev.state.page === 'viewer') {
      if (presence.users.delete(ev.state.sessionId)) renderPresence();
      return;
    }
    if (ev.kind === 'leave') {
      presence.users.delete(ev.state.sessionId);
    } else {
      presence.users.set(ev.state.sessionId, ev.state);
    }
    renderPresence();
  });

  // Send an initial heartbeat so others see us right away, then keep
  // re-sending every 30s as a keepalive (server TTL is 120s, so we get
  // ~3 retries of slack before the server drops us on a flaky network).
  sendPresenceHeartbeat();
  presence.hbInterval = setInterval(sendPresenceHeartbeat, 30000);

  // Paint immediately so our own avatar shows without waiting for someone
  // else's event. The SSE listener filters our own echo *before* it would
  // call renderPresence, so a lone editor would otherwise see an empty strip
  // until another user appears.
  renderPresence();

  // Best-effort tell-everyone-we-left on tab close. sendBeacon is fire-and-
  // forget and survives the page unload that breaks normal fetch.
  window.addEventListener('pagehide', () => {
    if (!presence.me) return;
    const body = JSON.stringify({ sessionId: presence.me.sessionId });
    navigator.sendBeacon('/api/presence/leave', new Blob([body], { type: 'application/json' }));
  });
}

// markPresenceDirty schedules a heartbeat after a short debounce so rapid
// selection changes don't flood the server. Called from selection/slide-change
// hooks throughout the editor.
let presenceDebounce = null;
function markPresenceDirty() {
  if (!presence.me) return;
  if (presenceDebounce) return;
  presenceDebounce = setTimeout(() => {
    presenceDebounce = null;
    sendPresenceHeartbeat();
  }, 150);
}

function sendPresenceHeartbeat() {
  if (!presence.me) return;
  const body = {
    sessionId: presence.me.sessionId,
    color: presence.me.color,
    slideId: state.currentID || '',
    selection: state.selectedIDs ? Array.from(state.selectedIDs) : [],
    page: 'editor',
  };
  af('/api/presence/heartbeat', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  }).then(r => {
    // af already prompted and retried once; a 401 here means the user
    // dismissed the unlock dialog. Stop the 30s keepalive rather than
    // 401 (and re-prompt) forever. The next successful heartbeat (from a
    // selection change after the user unlocks) restarts it.
    if (r.status === 401) {
      if (presence.hbInterval) { clearInterval(presence.hbInterval); presence.hbInterval = null; }
    } else if (r.ok && !presence.hbInterval) {
      presence.hbInterval = setInterval(sendPresenceHeartbeat, 30000);
    }
  }).catch(() => { /* best effort */ });
}

// renderPresence repaints the avatar strip and per-element/per-thumb badges.
// Called on every presence event and after our own state changes. Most
// events are 30s keepalives that change nothing, so the strip and rail dots
// are keyed reconciles: a node is rebuilt only when what it shows changed,
// and an unchanged <img> is never re-created (no gravatar refetch/flash).
function renderPresence() {
  const strip = $('presence-strip');
  if (!strip) return;
  // Show our own avatar first so the user sees how others see them. Built
  // from presence.me + live state — never goes through the SSE roundtrip
  // since we filter our own echoes out of presence.users.
  const list = [];
  if (presence.me) {
    list.push({
      sessionId: presence.me.sessionId,
      username: presence.me.username,
      displayName: presence.me.displayName,
      image: presence.me.image,
      color: presence.me.color,
      slideId: state.currentID || '',
      isSelf: true,
    });
  }
  const others = Array.from(presence.users.values());
  others.sort((a, b) => (a.username || '').localeCompare(b.username || ''));
  list.push(...others);

  const existing = new Map();
  for (const n of strip.children) if (n.dataset.sid) existing.set(n.dataset.sid, n);
  let prev = null;
  for (const u of list) {
    const label = avatarLabel(u);
    const suffix = u.isSelf
      ? ' (you)'
      : u.slideId === state.currentID
        ? ' (this slide)'
        : u.slideId ? ' (another slide)' : '';
    const other = !u.isSelf && u.slideId !== state.currentID;
    const gURL = avatarImageURL(u) || '';
    const sig = [label, u.color || '', gURL, !!u.isSelf].join('\u0000');
    let a = existing.get(u.sessionId);
    existing.delete(u.sessionId);
    if (!a || a._presSig !== sig) {
      const fresh = presenceAvatarNode('presence-avatar', u, label, gURL);
      if (u.isSelf) fresh.classList.add('self');
      fresh.dataset.sid = u.sessionId;
      fresh._presSig = sig;
      if (a) a.replaceWith(fresh);
      a = fresh;
    }
    // Cheap per-render bits: no node rebuild needed.
    a.classList.toggle('on-other-slide', other);
    const title = `${label}${suffix}`;
    if (a.title !== title) a.title = title;
    const want = prev ? prev.nextSibling : strip.firstChild;
    if (want !== a) strip.insertBefore(a, want);
    prev = a;
  }
  for (const n of existing.values()) n.remove();
  // Anything not keyed (legacy content) goes too.
  for (const n of [...strip.children]) if (!n.dataset.sid) n.remove();

  renderPresenceRings();
  renderPresenceRailDots();
}

// presenceAvatarNode builds one avatar: the letter fallback always present
// underneath; if the image loads we layer it on top via an absolutely
// positioned <img>. If it errors out (offline, CSP, no avatar) we just
// remove it and the letter shows through.
function presenceAvatarNode(className, u, label, gURL) {
  const a = document.createElement('span');
  a.className = className;
  a.style.background = u.color || '#888';
  a.textContent = label.slice(0, 1);
  if (gURL) {
    const img = document.createElement('img');
    img.src = gURL;
    img.alt = '';
    img.className = 'presence-avatar-img';
    img.onerror = () => img.remove();
    a.appendChild(img);
  }
  return a;
}

// renderPresenceRings draws a colored ring around every element other users
// have selected on the current slide. The rings are absolutely positioned
// inside the canvas-scaler so they share the canvas's transform.
function renderPresenceRings() {
  const scaler = $('canvas-scaler');
  if (!scaler) return;
  // Clear previous rings (they're reapplied every render).
  scaler.querySelectorAll('.presence-ring').forEach(n => n.remove());
  if (!state.currentSlide) return;
  const elsByID = new Map(state.currentSlide.elements.map(e => [e.id, e]));
  for (const u of presence.users.values()) {
    if (u.slideId !== state.currentID) continue;
    if (!Array.isArray(u.selection) || u.selection.length === 0) continue;
    for (const eid of u.selection) {
      const el = elsByID.get(eid);
      if (!el) continue;
      const ring = document.createElement('div');
      ring.className = 'presence-ring';
      ring.style.left = el.position.x + 'px';
      ring.style.top = el.position.y + 'px';
      ring.style.width = el.size.w + 'px';
      ring.style.height = el.size.h + 'px';
      ring.style.borderColor = u.color || '#888';
      const tag = document.createElement('div');
      tag.className = 'presence-ring-tag';
      tag.style.background = u.color || '#888';
      tag.textContent = avatarLabel(u);
      ring.appendChild(tag);
      scaler.appendChild(ring);
    }
  }
}

// renderPresenceRailDots paints a small dot per other-user on each slide
// thumbnail so you can see "who's where" in the rail at a glance. Each thumb
// remembers what it shows (_presSig) and is only touched when that changes.
function renderPresenceRailDots() {
  // Group users by slideId.
  const bySlide = new Map();
  for (const u of presence.users.values()) {
    if (!u.slideId) continue;
    if (!bySlide.has(u.slideId)) bySlide.set(u.slideId, []);
    bySlide.get(u.slideId).push(u);
  }
  document.querySelectorAll('.thumb').forEach(t => {
    const users = bySlide.get(t.dataset.id) || [];
    const sig = users.map(u => [u.sessionId, avatarLabel(u), u.color || '', avatarImageURL(u) || ''].join('\u0000')).join('\u0001');
    const old = t.querySelector(':scope > .thumb-presence');
    // Skip when unchanged — unless the dots we think are there went missing
    // (the thumb's content was rebuilt under us).
    if (t._presSig === sig && (!sig || old)) return;
    t._presSig = sig;
    if (old) old.remove();
    if (!users.length) return;
    const wrap = document.createElement('div');
    wrap.className = 'thumb-presence';
    for (const u of users) {
      // Same letter+image pattern as the toolbar strip, just smaller.
      const label = avatarLabel(u);
      const av = presenceAvatarNode('thumb-presence-avatar', u, label, avatarImageURL(u));
      av.title = label;
      wrap.appendChild(av);
    }
    t.appendChild(wrap);
  });
}

// Listen for deck-mutation events from other tabs and refresh accordingly.
// Echoes of our own writes (matching SLIDES_ORIGIN) are dropped; everything
// else triggers a coalesced refresh so a multi-event commit (delete + putDeck)
// only repaints once.
let deckSubscribed = false;
let deckRefreshTimer = null;
let pendingRemote = { rail: false, currentID: null, slideIDs: new Set(), allThumbs: false };
function ensureDeckEvents() {
  if (deckSubscribed) return;
  deckSubscribed = true;
  SharedSSE.subscribe('deck', 'deck', e => {
    let payload = null;
    try { payload = JSON.parse(e.data); } catch { return; }
    if (!payload || payload.origin === SLIDES_ORIGIN) return;
    pendingRemote.rail = true;
    // Track *which* thumbnails the event invalidates so the refresh renders
    // only those instead of the whole deck. slide-delete/slide-order only
    // change membership/order (existing thumbs stay valid); a deck-level
    // event (title/theme/canvas) can restyle every slide, so those keep the
    // render-everything behavior.
    const kind = payload.kind || '';
    if (kind === 'slide-create' || kind === 'slide-update') {
      if (payload.slideId) pendingRemote.slideIDs.add(payload.slideId);
    } else if (kind !== 'slide-delete' && kind !== 'slide-order') {
      pendingRemote.allThumbs = true;
    }
    // If the slide currently being edited changed remotely, mark it for
    // reload. Skip if the local copy is dirty — we'd rather keep the user's
    // unsaved edits than clobber them with the remote version.
    if (payload.slideId && state.currentID && payload.slideId === state.currentID) {
      pendingRemote.currentID = state.currentID;
    }
    if (deckRefreshTimer) return;
    deckRefreshTimer = setTimeout(() => {
      deckRefreshTimer = null;
      applyRemoteDeckChange();
    }, 200);
  });
}

async function applyRemoteDeckChange() {
  const wantRail = pendingRemote.rail;
  const reloadID = pendingRemote.currentID;
  const changedThumbs = pendingRemote.slideIDs;
  const allThumbs = pendingRemote.allThumbs;
  pendingRemote = { rail: false, currentID: null, slideIDs: new Set(), allThumbs: false };
  if (!wantRail) return;
  try {
    const fresh = await api.deck();
    state.deck = fresh;
    state.slideIDs = fresh.slides || [];
    // If the current slide was deleted remotely, fall back to the closest
    // surviving slide (or clear if none remain).
    if (state.currentID && !state.slideIDs.includes(state.currentID)) {
      const next = state.slideIDs[0] || null;
      state.currentID = next;
      state.currentSlide = null;
      if (next) await selectSlide(next);
    } else if (reloadID && reloadID === state.currentID) {
      if (!state.dirty) {
        // Clean tab: pull the updated slide content directly.
        state.currentSlide = await api.slide(reloadID);
        state.currentSlideVersion = state.currentSlide.version || 0;
        resetHistoryToCurrent();
        renderCanvas();
        renderInspector();
      } else {
        // Dirty tab: don't clobber the user's in-progress edits, but flag
        // that the next save will hit a 409 so they aren't surprised.
        const banner = $('dirty');
        banner.textContent = '● unsaved · remote change pending';
        banner.classList.remove('clean');
      }
    }
    await refreshThumbs(allThumbs ? undefined : [...changedThumbs]);
  } catch (e) {
    console.warn('remote deck refresh failed', e);
  }
}

// Stream a server-side command via SSE. Calls onLine(text, stream) for every
// stdout/stderr line, onDone(exitCode) at end, onError(message) on transport
// failure. Returns an AbortController so callers can cancel.
function runTerminalCommand(command, cwd, { onLine, onDone, onError, useTmp, context, prepare, cleanup, placeholders } = {}) {
  const ctrl = new AbortController();
  (window.SlidesAuth ? SlidesAuth.authedFetch : fetch)('/api/terminal/run', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ command, cwd: cwd || '', useTmp: !!useTmp, context: context || '', prepare: prepare || '', cleanup: cleanup || '', placeholders: !!placeholders }),
    signal: ctrl.signal,
  }).then(async resp => {
    if (!resp.ok) {
      const t = await resp.text().catch(() => '');
      onError && onError(`HTTP ${resp.status} ${t}`);
      return;
    }
    const reader = resp.body.getReader();
    const dec = new TextDecoder();
    let buf = '';
    let event = '';
    let dataLines = [];
    const flush = () => {
      if (!dataLines.length && !event) { event = ''; dataLines = []; return; }
      const data = dataLines.join('\n');
      let payload = null;
      try { payload = JSON.parse(data); } catch {}
      if (event === 'done') {
        onDone && onDone(payload && typeof payload.code === 'number' ? payload.code : -1);
      } else if (event === 'error') {
        onError && onError(data);
      } else if ((event === 'stdout' || event === 'stderr') && payload && typeof payload.line === 'string') {
        onLine && onLine(payload.line, event);
      }
      event = '';
      dataLines = [];
    };
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      let nl;
      while ((nl = buf.indexOf('\n')) >= 0) {
        const line = buf.slice(0, nl).replace(/\r$/, '');
        buf = buf.slice(nl + 1);
        if (line === '') { flush(); continue; }
        if (line.startsWith('event:')) event = line.slice(6).trim();
        else if (line.startsWith('data:')) dataLines.push(line.slice(5).replace(/^ /, ''));
      }
    }
    flush();
  }).catch(err => {
    if (err.name !== 'AbortError') onError && onError(err.message || String(err));
  });
  return ctrl;
}

// ---------- Boot ----------

async function boot() {
  // Editor is gated: block boot until the user has unlocked. The dialog
  // detects whether to show "set" or "unlock" mode based on server state.
  if (window.SlidesAuth) await SlidesAuth.ensureToken();
  // Settle no-admin display-name *before* anything else fires a request, so
  // the very first /api/me call already carries X-Slides-Username.
  await NoAdmin.ensure();
  ensureDeckEvents();
  ensurePresence();
  state.deck = await api.deck();
  state.slideIDs = state.deck.slides || [];
  $('deck-title').value = state.deck.title || '';

  const themeLink = document.getElementById('prism-theme-link');
  if (themeLink) {
    const codeTheme = state.deck.theme?.codeTheme || 'prism';
    themeLink.href = '/static/prism/' + codeTheme + '.min.css';
  }
  await refreshThumbs();
  if (state.slideIDs.length > 0) {
    const m = /^#(\d+)$/.exec(location.hash);
    const idx = m ? Math.max(0, Math.min(state.slideIDs.length - 1, parseInt(m[1], 10) - 1)) : 0;
    await selectSlide(state.slideIDs[idx]);
  } else {
    renderRail();
    renderCanvas();
  }
  fitCanvas();
  window.addEventListener('resize', fitCanvasRAF);
  window.addEventListener('beforeunload', e => {
    if (state.dirty) { e.preventDefault(); e.returnValue = ''; }
  });
  document.addEventListener('keydown', onKeyDown);
  window.addEventListener('paste', onPaste);

  // Click-empty-canvas to deselect (or start marquee).
  $('canvas-area').addEventListener('mousedown', e => {
    if (e.target === $('canvas-area') || e.target === $('canvas-scaler') || e.target.classList.contains('canvas-stage')) {
      // If a table cell is active, clicking outside any element clears it.
      if (state.activeCell) {
        clearActiveCell();
        return;
      }
      // If we're entered into a container cell, exit it first.
      if (state.activeContainerCell) {
        exitActiveContainerCell();
        return;
      }
      // If we're inside a container, an empty-canvas click first exits the
      // container (one click = leave; second click = start marquee).
      if (state.activeContainerID) {
        exitActiveContainer();
        return;
      }
      startMarquee(e);
    }
  });

  // Drag-drop image files anywhere on the canvas area.
  const area = $('canvas-area');
  ['dragenter', 'dragover'].forEach(ev => area.addEventListener(ev, e => {
    if (e.dataTransfer?.types?.includes('Files')) {
      e.preventDefault();
      area.classList.add('drag-target');
    }
  }));
  ['dragleave', 'drop'].forEach(ev => area.addEventListener(ev, e => {
    area.classList.remove('drag-target');
  }));
  area.addEventListener('drop', async e => {
    if (!e.dataTransfer?.files?.length) return;
    e.preventDefault();
    if (!state.currentSlide) return;
    pushHistory();
    const r = $('canvas-scaler').getBoundingClientRect();
    const dropX = (e.clientX - r.left) / state.scale;
    const dropY = (e.clientY - r.top)  / state.scale;
    for (const f of e.dataTransfer.files) {
      if (!f.type.startsWith('image/')) continue;
      const path = await uploadFile(f);
      if (!path) continue;
      const w = 600, h = 400;
      const maxZ = state.currentSlide.elements.reduce((m, x) => Math.max(m, x.z || 0), 0);
      state.currentSlide.elements.push({
        id: 'e' + Math.random().toString(36).slice(2, 8),
        type: 'image',
        position: { x: Math.round(dropX - w / 2), y: Math.round(dropY - h / 2) },
        size: { w, h },
        transform: { scale: { x: 1, y: 1 }, rotate: 0, skew: { x: 0, y: 0 } },
        align: { h: 'center', v: 'middle' },
        z: maxZ + 1,
        content: { src: stripAssetPrefix(path), fit: 'contain' },
      });
    }
    commitDirty();
    renderCanvas();
    renderInspector();
  });
}

// stripAutoplay removes the autoplay attribute (and our delayed-autoplay
// marker) from the server-rendered HTML before it goes into thumbnails or
// any other editor-side surface. Browsers would otherwise start playing
// audio/video in thumbs the moment they hit the DOM.
function stripAutoplay(html) {
  return (html || '')
    .replace(/\s+autoplay(?==|\s|>|\/>)/gi, '')
    .replace(/\s+data-autoplay-delay="[^"]*"/gi, '');
}

// ---------- Rail ----------

// refreshThumbs re-renders rail thumbnails and the slide-summary state, then
// repaints the rail. With no argument every slide is re-rendered (boot, theme
// or canvas changes, asset rewrites). With an array only those ids — plus any
// slide that has no thumbnail yet (e.g. created remotely) — are re-rendered,
// so a remote edit of one slide no longer re-renders the whole deck. Renders
// run in parallel instead of one-at-a-time.
async function refreshThumbs(ids) {
  let want;
  if (Array.isArray(ids)) {
    const w = new Set(ids.filter(id => state.slideIDs.includes(id)));
    for (const id of state.slideIDs) {
      if (!(id in state.thumbHTML)) w.add(id);
    }
    want = [...w];
  } else {
    want = state.slideIDs;
  }
  await Promise.all(want.map(async id => {
    try { state.thumbHTML[id] = stripAutoplay(await api.render(id)); }
    catch (e) { console.warn('render', id, e); }
  }));
  // Drop thumbnails of slides that no longer exist so renderRail's
  // change-detection (and memory) stays clean.
  const live = new Set(state.slideIDs);
  for (const id of Object.keys(state.thumbHTML)) {
    if (!live.has(id)) delete state.thumbHTML[id];
  }
  const list = await fetch('/api/slides').then(r => r.json());
  state.slideTitles = {};
  state.slideVis = {};
  state.slideTemplates = {};
  for (const s of list) {
    state.slideTitles[s.id] = s.title || '';
    const vis = slideVisOf(s);
    if (vis) state.slideVis[s.id] = vis;
    if (s.template) state.slideTemplates[s.id] = true;
  }
  renderRail();
}

// renderRail reconciles the thumbnail rail against state.slideIDs instead of
// tearing it down and rebuilding every thumb. Existing thumbs are reused and
// only the bits that changed are touched; in particular the expensive frame
// repaint (server HTML + Prism/mermaid/KaTeX/QR/chart decorators) runs only
// when that slide's thumbnail HTML (or the deck theme the decorators read)
// actually changed. Listeners are delegated to the rail container, so none
// are re-attached here.
function renderRail() {
  const rail = $('rail-list');
  ensureRailDelegates(rail);
  // After the rail is reconciled, presence dots are re-painted: any thumb
  // whose skeleton was rebuilt lost its dot. Microtask so renderRail
  // finishes first; renderPresenceRailDots is idempotent.
  queueMicrotask(() => { try { renderPresenceRailDots(); } catch {} });
  // fitThumb during the loop below runs before this batch of thumbs has its
  // final laid-out width (clientWidth can be 0 on first paint / load), so its
  // scale is skipped or stale. Re-fit every frame once layout has settled.
  requestAnimationFrame(() => {
    fitThumbs(document.querySelectorAll('#rail-list .thumb-frame'));
  });
  // Chart thumbnails take the deck theme as an out-of-band input, so a theme
  // change must invalidate frames even when the slide HTML is identical.
  const themeKey = JSON.stringify((state.deck && state.deck.theme) || {});
  const byID = new Map();
  rail.querySelectorAll(':scope > .thumb').forEach(n => byID.set(n.dataset.id, n));
  const seen = new Set();
  let cursor = rail.firstElementChild;
  state.slideIDs.forEach((id, i) => {
    seen.add(id);
    let t = byID.get(id);
    if (!t) {
      t = document.createElement('div');
      t.dataset.id = id;
      t.draggable = true;
    }
    updateThumb(t, id, i, themeKey);
    // Keyed reorder: when the thumb is already in place, just advance;
    // otherwise insert (or move) it before the cursor.
    if (t === cursor) {
      cursor = cursor.nextElementSibling;
    } else {
      rail.insertBefore(t, cursor);
    }
  });
  byID.forEach((n, id) => { if (!seen.has(id)) n.remove(); });
}

// updateThumb brings one rail thumb up to date. The skeleton (buttons, badges,
// label) is rebuilt only when its inputs change; the slide number and active
// highlight are patched in place; the frame is repainted only when the
// thumbnail HTML or theme changed.
function updateThumb(t, id, i, themeKey) {
  const vis = state.slideVis[id] || '';
  const hidden = vis === 'hidden';
  const badge = SLIDE_VIS_BADGE[vis];
  const isTpl = !!(state.slideTemplates && state.slideTemplates[id]);
  const title = (state.slideTitles && state.slideTitles[id]) || '';
  t.className = 'thumb' + (id === state.currentID ? ' active' : '') + (hidden ? ' hidden-slide' : '') + (vis && !hidden ? ' partial-slide' : '');
  const sig = vis + '|' + isTpl + '|' + title;
  if (t._railSig !== sig) {
    t._railSig = sig;
    const hideTitle = vis ? 'Show everywhere (viewer and print)' : 'Hide from viewer and print';
    const hideIcon = vis ? '👁' : '⦸';
    t.innerHTML = `
      <div class="thumb-num">${i + 1}</div>
      <div class="thumb-actions">
        <button title="Add slide after this one" data-act="add">+</button>
        <button title="${hideTitle}" data-act="hide">${hideIcon}</button>
        <button title="Duplicate" data-act="dup">⧉</button>
        <button title="Delete" data-act="del">×</button>
      </div>
      ${badge ? `<div class="thumb-hidden-badge${hidden ? '' : ' partial'}" title="${badge.title}">${badge.label}</div>` : ''}
      ${isTpl ? '<div class="thumb-template-badge" title="Template for new slides">template</div>' : ''}
      <div class="thumb-frame"></div>
      <div class="thumb-label" title="${escAttr(title)}">${title ? escHTML(title) : ''}</div>
    `;
    t._thumbKey = undefined; // frame node was just recreated — force repaint
  } else {
    const num = t.querySelector('.thumb-num');
    if (num && num.textContent !== String(i + 1)) num.textContent = String(i + 1);
  }
  const key = themeKey + '\u0000' + (state.thumbHTML[id] || '');
  if (t._thumbKey !== key) {
    t._thumbKey = key;
    paintThumbFrame(t.querySelector('.thumb-frame'), id);
  }
}

// ensureRailDelegates attaches one set of delegated listeners to the rail
// container — replacing the five per-thumb listeners the old renderRail
// re-attached on every rebuild. Idempotent.
function ensureRailDelegates(rail) {
  if (rail._delegated) return;
  rail._delegated = true;
  rail.addEventListener('click', e => {
    const t = e.target.closest('.thumb');
    if (!t) return;
    const id = t.dataset.id;
    const btn = e.target.closest('button[data-act]');
    if (btn) {
      e.stopPropagation();
      switch (btn.dataset.act) {
        case 'add':  addSlideAfter(id, btn); break;
        case 'hide': setSlideVisibility(id, state.slideVis[id] ? '' : 'hidden'); break;
        case 'dup':  duplicate(id); break;
        case 'del':  deleteSlide(id); break;
      }
      return;
    }
    if (e.target.closest('button')) return;
    selectSlide(id);
  });
  rail.addEventListener('dragstart', e => {
    const t = e.target.closest('.thumb');
    if (!t) return;
    e.dataTransfer.setData('text/plain', t.dataset.id);
    e.dataTransfer.effectAllowed = 'move';
    t.classList.add('dragging');
    startRailAutoScroll();
  });
  rail.addEventListener('dragend', e => {
    const t = e.target.closest('.thumb');
    if (t) t.classList.remove('dragging');
    document.querySelectorAll('.thumb').forEach(x => x.classList.remove('drop-above', 'drop-below'));
    stopRailAutoScroll();
  });
  rail.addEventListener('dragover', e => {
    const t = e.target.closest('.thumb');
    if (!t) return;
    e.preventDefault();
    const r = t.getBoundingClientRect();
    const above = e.clientY < r.top + r.height / 2;
    t.classList.toggle('drop-above', above);
    t.classList.toggle('drop-below', !above);
  });
  rail.addEventListener('dragleave', e => {
    const t = e.target.closest('.thumb');
    if (!t) return;
    // Ignore moves between a thumb's own children.
    if (e.relatedTarget && t.contains(e.relatedTarget)) return;
    t.classList.remove('drop-above', 'drop-below');
  });
  rail.addEventListener('drop', async e => {
    const t = e.target.closest('.thumb');
    if (!t) return;
    e.preventDefault();
    stopRailAutoScroll();
    const draggedID = e.dataTransfer.getData('text/plain');
    const targetID = t.dataset.id;
    if (draggedID === targetID) return;
    const r = t.getBoundingClientRect();
    const above = e.clientY < r.top + r.height / 2;
    const targetIdx = state.slideIDs.indexOf(targetID);
    let to = above ? targetIdx : targetIdx + 1;
    const fromIdx = state.slideIDs.indexOf(draggedID);
    if (fromIdx < to) to -= 1;
    const updated = await api.move(draggedID, to);
    state.deck = updated;
    state.slideIDs = updated.slides;
    renderRail();
  });
}

// Slide visibility. Three flags on the slide (hidden, hideInView,
// hideInPrint) collapse into one mode for the editor:
//   ''          shown in the viewer/presenter and in print/PDF/PNG
//   'hidden'    shown nowhere (editor only)
//   'viewOnly'  viewer/presenter only — left out of print (hideInPrint)
//   'printOnly' print/PDF/PNG only — left out of the viewer (hideInView)
const SLIDE_VIS_BADGE = {
  hidden:    { label: 'hidden',     title: 'Hidden from viewer and print' },
  viewOnly:  { label: 'view only',  title: 'Shown in the viewer, left out of print/PDF/PNG' },
  printOnly: { label: 'print only', title: 'Printed/exported, left out of the viewer' },
};

function slideVisOf(s) {
  if (!s) return '';
  if (s.hidden || (s.hideInView && s.hideInPrint)) return 'hidden';
  if (s.hideInPrint) return 'viewOnly';
  if (s.hideInView) return 'printOnly';
  return '';
}
function slideHiddenInView(id) { const v = state.slideVis[id]; return v === 'hidden' || v === 'printOnly'; }
function slideHiddenInPrint(id) { const v = state.slideVis[id]; return v === 'hidden' || v === 'viewOnly'; }

// setSlideOnlyIf asks for the slide's condition on a deck value. The editor
// keeps showing the slide; viewer, print and exports leave it out.
async function setSlideOnlyIf(id) {
  let sl;
  if (state.currentID === id && state.currentSlide) {
    sl = state.currentSlide;
  } else {
    try { sl = await api.slide(id); }
    catch (e) { console.warn('setSlideOnlyIf read', id, e); return; }
  }
  const v = prompt('Show this slide only when a deck value matches.\nForms: name=value, name!=value, name. Empty: always.', sl.onlyIf || '');
  if (v === null) return;
  if (v.trim()) sl.onlyIf = v.trim(); else delete sl.onlyIf;
  try { await api.putSlide(sl); }
  catch (e) { console.warn('setSlideOnlyIf write', id, e); return; }
  if (state.currentID === id) state.currentSlide = sl;
}

async function setSlideVisibility(id, mode) {
  let sl;
  if (state.currentID === id && state.currentSlide) {
    sl = state.currentSlide;
  } else {
    try { sl = await api.slide(id); }
    catch (e) { console.warn('setSlideVisibility read', id, e); return; }
  }
  if (slideVisOf(sl) === mode) return;
  // Each mode sets exactly one flag (old decks may carry combinations).
  delete sl.hidden; delete sl.hideInView; delete sl.hideInPrint;
  if (mode === 'hidden') sl.hidden = true;
  else if (mode === 'viewOnly') sl.hideInPrint = true;
  else if (mode === 'printOnly') sl.hideInView = true;
  try { await api.putSlide(sl); }
  catch (e) { console.warn('setSlideVisibility write', id, e); return; }
  if (mode) state.slideVis[id] = mode; else delete state.slideVis[id];
  if (state.currentID === id) state.currentSlide = sl;
  renderRail();
}

// ---------- Lazy renderer libraries ----------
// mermaid / KaTeX / chart / QR are not in editor.html: needLib() reports
// whether a library is usable and, when it isn't, starts loading it (once).
// When it lands, the canvas is rebuilt and every painted thumb frame is
// re-decorated, so callers simply skip rendering until then.
let _libRepaintQueued = false;
function needLib(name) {
  if (window.SlidesLibs.has(name)) return true;
  window.SlidesLibs.ensure(name).then(scheduleLibRepaint, err => console.warn('lazy lib', name, err));
  return false;
}
function scheduleLibRepaint() {
  if (_libRepaintQueued) return;
  _libRepaintQueued = true;
  requestAnimationFrame(() => {
    _libRepaintQueued = false;
    if (state.currentSlide) renderCanvasRAF(true);
    document.querySelectorAll('.thumb-frame').forEach(decorateThumbFrame);
  });
}

// decorateThumbFrame runs the client-side renderers over server-rendered
// slide HTML (rail thumbnail or add-picker preview). Each one skips nodes it
// already wired, so re-running it after a lazy library arrives is cheap.
function decorateThumbFrame(frame) {
  renderMermaidsIn(frame);
  renderQRCodesIn(frame);
  // .el-math (standalone) and .el-math-inline (inside text) both rendered.
  renderMathsIn(frame);
  if (frame.querySelector('.el-chart') && needLib('chart')) {
    window.Slides.chart.renderChartsIn(frame, state.deck && state.deck.theme);
  }
}

// paintThumbFrame fills a .thumb-frame (rail thumbnail or add-picker preview)
// with the slide's server-rendered HTML, scales it to the frame, and runs the
// same client-side decorators the rail uses (Prism, scoped code themes, mermaid,
// QR, math, charts) so the preview matches the real slide.
function paintThumbFrame(frame, id) {
  if (!frame) return;
  frame.innerHTML = state.thumbHTML[id] || '';
  scheduleThumbFit(frame);
  if (window.SlidesPrismScoped) window.SlidesPrismScoped.applyScopedThemes(frame);
  if (window.Prism) Prism.highlightAllUnder(frame);
  decorateThumbFrame(frame);
}

function fitThumb(frame) {
  fitThumbs([frame]);
}

// fitThumbs scales each frame's .slide-canvas to the frame width. All widths
// are read before any transform is written, so a batch costs one layout
// instead of one per thumb (read-after-write forces a reflow each time).
function fitThumbs(frames) {
  if (!state.deck) return; // the rail's ResizeObserver fires before boot
  const cw = state.deck.canvas.width;
  const todo = [];
  for (const frame of frames) {
    const inner = frame.querySelector('.slide-canvas');
    if (!inner) continue;
    // clientWidth is 0 until the frame is laid out (first paint on load, or
    // while the rail is mid-animation). Applying a scale from a bogus width
    // leaves the thumbnail mis-sized; skip and let the deferred re-fit in
    // renderRail / the rail ResizeObserver catch it once layout settles.
    const fw = frame.clientWidth;
    if (fw) todo.push([inner, fw]);
  }
  for (const [inner, fw] of todo) inner.style.transform = `scale(${fw / cw})`;
}

// scheduleThumbFit defers a frame's fit to a microtask shared by every frame
// painted in the same task (a rail render paints many): the whole batch is
// measured in one layout, after all the innerHTML writes, still before paint.
const _thumbFitQueue = new Set();
function scheduleThumbFit(frame) {
  if (!_thumbFitQueue.size) {
    queueMicrotask(() => {
      const frames = [..._thumbFitQueue].filter(f => f.isConnected);
      _thumbFitQueue.clear();
      fitThumbs(frames);
    });
  }
  _thumbFitQueue.add(frame);
}

function scrollRailToActive() {
  const list = $('rail-list');
  if (!list) return;
  const active = list.querySelector('.thumb.active');
  if (!active) return;
  // The scroll viewport is the .rail ancestor (overflow-y: auto), not #rail-list.
  const scroller = list.closest('.rail') || list.parentElement;
  if (!scroller) return;
  const run = () => {
    const rView = scroller.getBoundingClientRect();
    const rThumb = active.getBoundingClientRect();
    if (rThumb.top < rView.top || rThumb.bottom > rView.bottom) {
      active.scrollIntoView({ block: 'center' });
    }
  };
  // Defer to next frame so thumbnail heights have settled after renderRail().
  requestAnimationFrame(run);
}

// Native HTML5 drag-and-drop doesn't auto-scroll inner overflow containers
// (only the viewport), so the rail won't follow the cursor past its visible
// edges. We track pointer Y during drag and scroll the .rail container when
// the cursor is inside an edge band.
let railAutoScrollRAF = 0;
let railAutoScrollY = 0;
let railAutoScrollActive = false;
function onRailDragOverWindow(e) { railAutoScrollY = e.clientY; }
function startRailAutoScroll() {
  if (railAutoScrollActive) return;
  railAutoScrollActive = true;
  window.addEventListener('dragover', onRailDragOverWindow);
  const scroller = document.querySelector('.rail');
  if (!scroller) return;
  const EDGE = 60;       // px from edge that triggers scroll
  const MAX_SPEED = 18;  // px per frame at the very edge
  const tick = () => {
    if (!railAutoScrollActive) return;
    const r = scroller.getBoundingClientRect();
    const y = railAutoScrollY;
    let dy = 0;
    if (y > 0 && y < r.top + EDGE) {
      dy = -MAX_SPEED * (1 - Math.max(0, (y - r.top)) / EDGE);
    } else if (y > r.bottom - EDGE && y < r.bottom) {
      dy = MAX_SPEED * (1 - Math.max(0, (r.bottom - y)) / EDGE);
    }
    if (dy !== 0) scroller.scrollTop += dy;
    railAutoScrollRAF = requestAnimationFrame(tick);
  };
  railAutoScrollRAF = requestAnimationFrame(tick);
}
function stopRailAutoScroll() {
  railAutoScrollActive = false;
  if (railAutoScrollRAF) cancelAnimationFrame(railAutoScrollRAF);
  railAutoScrollRAF = 0;
  window.removeEventListener('dragover', onRailDragOverWindow);
}

// ---------- Slide selection / canvas ----------

async function selectSlide(id) {
  // Abort any preview running on the outgoing slide before we touch the
  // canvas, otherwise its in-flight WAAPI animations / setTimeouts would
  // write into elements that are about to be replaced (or worse, into
  // same-ID elements on the new slide).
  await awaitPreviewStopped();
  state.currentID = id;
  state.currentSlide = await api.slide(id);
  state.currentSlideVersion = state.currentSlide.version || 0;
  const idx = state.slideIDs.indexOf(id);
  if (idx >= 0) history.replaceState(null, '', '#' + (idx + 1));
  selectOnly(null);
  if (window.Timeline) Timeline.onSlideChange();
  resetHistoryToCurrent();
  renderRail();
  scrollRailToActive();
  renderCanvas();
  renderInspector();
  if (historyPanelOpen()) renderHistoryPanel(); // log follows the selected slide
  markPresenceDirty();
}

// Client-side renderer — mirrors render/render.go closely for WYSIWYG.
// When skipFit is true (during drag/resize) we skip layout reflow.
function renderCanvas(skipFit) {
  // A direct, synchronous render supersedes any pending coalesced rebuild —
  // drop the queued frame so it can't fire afterwards with stale follow-ups
  // (e.g. re-adding guides after up() cleared them). Guard against the flush
  // path itself, which calls renderCanvas re-entrantly.
  if (_rcRAF && !_rcRunning) { cancelAnimationFrame(_rcRAF); _rcRAF = 0; _rcAfter = []; _rcSkipFit = true; }
  // A full rebuild also covers any queued single-element patch.
  if (_reRAF) { cancelAnimationFrame(_reRAF); _reRAF = 0; }
  _rePending.clear();
  syncMoveStart(state.currentSlide);
  const scaler = $('canvas-scaler');
  const empty = $('canvas-empty');
  // Keep the bottom speaker-notes pane in step with the slide we're showing.
  renderNotesPane();
  // Re-paint other-user selection rings on the next microtask. Doing it after
  // the canvas finishes its work keeps rings synced with element geometry.
  queueMicrotask(() => { try { renderPresenceRings(); } catch {} });
  if (!state.currentID || !state.currentSlide) {
    scaler.innerHTML = '';
    scaler.style.display = 'none';
    empty.style.display = 'flex';
    empty.textContent = state.slideIDs.length === 0
      ? 'No slides yet — click "+ Slide" to add one.'
      : 'Select a slide from the rail.';
    return;
  }
  empty.style.display = 'none';
  scaler.style.display = 'block';
  const sl = state.currentSlide;
  // Resolve bound line endpoints to their targets' current anchor points so
  // connectors track shapes during drag/resize (this runs every repaint).
  reflowLines();
  scaler.style.background = sl.background?.color || '#ffffff';
  // Preview the letterbox color around the canvas: per-slide override, else the
  // deck default. Empty resets to the editor's default backdrop.
  const stageEl = document.querySelector('.canvas-stage');
  if (stageEl) stageEl.style.background = sl.outsideColor || state.deck?.theme?.outsideColor || '';
  if (sl.background?.image) {
    scaler.style.backgroundImage = `url('${assetDisplayURL(sl.background.image)}')`;
    scaler.style.backgroundSize = 'cover';
    scaler.style.backgroundPosition = 'center';
  } else {
    scaler.style.backgroundImage = '';
  }
  const deckCSS = sanitizeCustomCSS(state.deck.theme?.customCSS || '');
  const slideCSS = sanitizeCustomCSS(sl.customCSS || '');
  if (deckCSS) scaler.style.cssText += deckCSS;
  if (slideCSS) scaler.style.cssText += slideCSS;

  // sort by z so handles end up on top of all content
  const els = [...sl.elements].sort((a, b) => (a.z || 0) - (b.z || 0));
  scaler.innerHTML = '';
  for (const el of els) {
    const view = state.showEndState ? collapseElementEndState(sl, el) : applyInitsToElementView(sl, el);
    scaler.appendChild(buildElementNode(view));
  }
  if (state.selectedElID && handlesAllowedFor(state.selectedElID)) {
    const r = findElementAndOwner(state.selectedElID);
    const sel = r ? r.el : null;
    if (sel) {
      // Action ghosts and selection handles operate on the *base* element —
      // dragging mutates el.position directly. Inits aren't applied here, so
      // when an element has init actions, the handles draw at the base
      // position (which may differ from the rendered position). Edit the
      // init values from the inspector to move it visually.
      // Ghosts mark future positions in the start view; at a timeline moment
      // the element itself is the thing to drag.
      const ghosts = (window.Timeline && Timeline.editingMoment()) ? [] : buildActionGhosts(sel);
      for (const g of ghosts) scaler.appendChild(g);
      // For elements inside a container or container-cell the handles still
      // render in canvas-absolute coords (the scaler is the canvas root), so
      // we add the parent's top-left as an offset.
      const offset = parentOriginInCanvas(r);
      const hw = buildHandles(sel, offset);
      hw.dataset.handles = '1'; // findable by refreshSelectionHandles
      scaler.appendChild(hw);
    }
  }
  // Step-order badges: one per click-trigger action across all elements.
  // Walk slide-element order, then within each element walk action order;
  // each `click` action is its own step. `after-previous` actions inherit
  // the same step as the click that started the cluster (shown as 1.1, 1.2).
  // Skipped in end-state view — the badges describe the action timeline,
  // which doesn't apply when looking at the post-action snapshot.
  if (state.showEndState) {
    const guides = document.createElement('div');
    guides.id = 'guide-layer';
    guides.style.position = 'absolute';
    guides.style.inset = '0';
    guides.style.pointerEvents = 'none';
    guides.style.zIndex = 9999;
    scaler.appendChild(guides);
    afterCanvasRender();
    if (!skipFit) fitCanvas();
    return;
  }
  let step = 0;
  let subStep = 0;
  const slideActions = Array.isArray(sl.actions) ? sl.actions : [];
  const elByID = new Map(sl.elements.map(e => [e.id, e]));
  for (let i = 0; i < slideActions.length; i++) {
    const a = slideActions[i];
    if (a.trigger === 'init') continue;
    let label = '';
    if (a.trigger === 'click') {
      step++;
      subStep = 0;
      label = String(step);
    } else if ((a.trigger === 'after-previous' || a.trigger === 'with-previous') && step > 0) {
      subStep++;
      label = step + '.' + subStep;
    } else {
      continue;
    }
    const targetEl = elByID.get(a.target);
    if (!targetEl) continue;
    const badge = document.createElement('div');
    badge.className = 'step-badge';
    badge.textContent = label;
    const xOff = subStep * 28;
    const bp = visiblePos(targetEl);
    badge.style.cssText =
      `position:absolute;left:${bp.x + xOff}px;top:${bp.y}px;` +
      `transform:translate(-50%,-50%);min-width:28px;height:28px;` +
      `padding:0 6px;display:flex;align-items:center;justify-content:center;` +
      `background:${a.trigger === 'click' ? '#ff8c00' : '#ffb060'};color:#fff;` +
      `font-weight:700;font-size:13px;` +
      `border:2px solid #fff;border-radius:14px;z-index:9000;` +
      `pointer-events:none;box-shadow:0 1px 4px rgba(0,0,0,0.4);`;
    scaler.appendChild(badge);
  }
  // re-attach the guide layer (cleared by innerHTML reset above)
  const guides = document.createElement('div');
  guides.id = 'guide-layer';
  guides.style.position = 'absolute';
  guides.style.inset = '0';
  guides.style.pointerEvents = 'none';
  guides.style.zIndex = 9999;
  scaler.appendChild(guides);
  afterCanvasRender();
  if (!skipFit) fitCanvas();
}

// afterCanvasRender repaints the timeline playhead preview onto the fresh
// nodes (synchronously, so the start state never flashes) and refreshes the
// timeline tab.
function afterCanvasRender() {
  if (!window.Timeline) return;
  Timeline.applyPlayhead();
  Timeline.scheduleRender();
}

// renderCanvasRAF coalesces canvas rebuilds onto animation frames for the
// drag/resize/rotate hot path. A pointer move can fire ~120×/s; calling
// renderCanvas (which tears down and rebuilds every element node, re-running
// Prism/mermaid/KaTeX/chart renderers) on each one is the dominant source of
// drag jank. Instead we mark the canvas dirty and rebuild at most once per
// frame, then run any queued follow-up (guides, inspector geom) right after the
// rebuild so they draw against the fresh DOM. Callers pass skipFit=true on the
// hot path (fitCanvas isn't needed mid-gesture).
let _rcRAF = 0;
let _rcAfter = [];
let _rcSkipFit = true;
let _rcRunning = false;
function _rcFlush() {
  _rcRAF = 0;
  const skip = _rcSkipFit;
  const afters = _rcAfter;
  _rcSkipFit = true;
  _rcAfter = [];
  _rcRunning = true;
  try {
    renderCanvas(skip);
    for (const fn of afters) { try { fn(); } catch {} }
  } finally {
    _rcRunning = false;
  }
}
function renderCanvasRAF(skipFit, after) {
  // If any call in this frame wants a fit, honor it for the coalesced rebuild.
  _rcSkipFit = _rcSkipFit && !!skipFit;
  if (typeof after === 'function') _rcAfter.push(after);
  if (_rcRAF) return;
  _rcRAF = requestAnimationFrame(_rcFlush);
}
// Run any pending coalesced rebuild now, so the gesture's final frame is on
// screen before up()/commitDirty() runs. Called from commitDirty so every
// gesture that ends with a state change flushes deterministically.
function flushRenderCanvasRAF() {
  if (_rcRAF) {
    cancelAnimationFrame(_rcRAF);
    _rcFlush();
  }
  if (_reRAF) {
    cancelAnimationFrame(_reRAF);
    _reFlush();
  }
}

// renderElementRAF is the content-edit counterpart of renderCanvasRAF: an
// inspector keystroke that changes one element's content rebuilds only that
// element's node (its top-level ancestor, for a container/table child) once
// per frame, instead of the whole canvas — so typing next to a mermaid
// diagram or a chart doesn't re-render them. Geometry is untouched by these
// edits, so handles, guides, ghosts, badges and presence rings stay valid.
// Anything patchElementNode can't handle falls back to a full rebuild.
let _reRAF = 0;
const _rePending = new Set();
function renderElementRAF(el) {
  if (!el) return renderCanvasRAF();
  if (_rcRAF) return; // a full rebuild is already queued and covers this
  _rePending.add(el.id);
  if (!_reRAF) _reRAF = requestAnimationFrame(_reFlush);
}
function _reFlush() {
  _reRAF = 0;
  const ids = [..._rePending];
  _rePending.clear();
  if (_rcRAF) return;
  for (const id of ids) {
    if (!patchElementNode(id)) { renderCanvas(true); return; }
  }
}

// patchElementNode replaces the canvas node of element `id`'s top-level
// ancestor with a freshly built one. Returns false (caller does a full
// rebuild) when the element is gone, its node isn't on the canvas, or it is a
// line (content like stroke width reshapes a line's box and its bindings).
function patchElementNode(id) {
  const sl = state.currentSlide;
  const scaler = $('canvas-scaler');
  if (!sl || !scaler) return false;
  const r = findElementAndOwner(id);
  if (!r) return false;
  let root = r.el;
  if (r.container) root = r.container;
  else if (r.cellRef) root = sl.elements.find(e => e.id === r.cellRef.tableID);
  if (!root || !sl.elements.includes(root) || isLine(root)) return false;
  const esc = window.CSS && CSS.escape ? CSS.escape(root.id) : root.id;
  const old = scaler.querySelector(':scope > .el[data-id="' + esc + '"]');
  if (!old) return false;
  const view = state.showEndState ? collapseElementEndState(sl, root) : applyInitsToElementView(sl, root);
  old.replaceWith(buildElementNode(view));
  if (window.Timeline) Timeline.applyPlayhead();
  return true;
}

// refreshSelectionHandles re-seats the selection handles against the current
// element geometry without a full canvas rebuild. Used by the inspector's
// keystroke path.
function refreshSelectionHandles() {
  const scaler = $('canvas-scaler');
  if (!scaler) return;
  scaler.querySelectorAll(':scope > [data-handles]').forEach(n => n.remove());
  if (!state.selectedElID || !handlesAllowedFor(state.selectedElID)) return;
  const r = findElementAndOwner(state.selectedElID);
  if (!r || !r.el) return;
  const hw = buildHandles(r.el, parentOriginInCanvas(r));
  hw.dataset.handles = '1';
  scaler.appendChild(hw);
}

// slideHasLineBoundTo reports whether any line on the slide (top level, in a
// container, or in a table container-cell) has an endpoint bound to elID —
// in which case moving elID must reflow that line, so the cheap single-node
// patch below can't be used.
function slideHasLineBoundTo(sl, elID) {
  const bound = list => list.some(e => isLine(e) && ['from', 'to'].some(k => {
    const pt = e.content && e.content[k];
    return pt && pt.bind && pt.bind.elementId === elID;
  }));
  if (bound(sl.elements)) return true;
  for (const e of sl.elements) {
    if (e.type === 'container') {
      if (bound(containerChildren(e))) return true;
    } else if (e.type === 'table') {
      for (const cc of tableContainerCells(e)) {
        if (bound(cc.elements)) return true;
      }
    }
  }
  return false;
}

// patchInspectorGeometry is the keystroke path for the inspector's numeric
// geometry fields (x/y/w/h, scale, rotate, skew, z, opacity, padding):
// restyle the edited element's node in place and re-seat the selection
// handles, instead of tearing down and rebuilding every element on the slide
// (renderCanvas re-runs Prism/mermaid/KaTeX/chart for everything). Falls back
// to a coalesced full rebuild whenever the geometry influences more than the
// element's own box: lines (their SVG must be redrawn), end-state view, slide
// actions targeting the element (ghosts / step badges / init-adjusted views),
// or a connector bound to it. The inputs' change/blur runs a full
// renderCanvas() to normalize everything.
function patchInspectorGeometry(el) {
  const sl = state.currentSlide;
  const esc = window.CSS && CSS.escape ? CSS.escape(el.id) : el.id;
  const node = sl && document.querySelector('#canvas-scaler .el[data-id="' + esc + '"]');
  const acts = (sl && Array.isArray(sl.actions)) ? sl.actions : [];
  if (!node || state.showEndState || isLine(el) || el.customCSS ||
      acts.some(a => a.target === el.id) ||
      slideHasLineBoundTo(sl, el.id)) {
    renderCanvasRAF(true);
    return;
  }
  // Only the pure-geometry subset of applyElementStyle: the fill* renderers
  // (container, table, math) override display/alignment/overflow on the same
  // node, so re-applying the full base style would corrupt them.
  const s = node.style;
  s.left = el.position.x + 'px';
  s.top = el.position.y + 'px';
  s.width = el.size.w + 'px';
  s.height = el.size.h + 'px';
  s.zIndex = el.z || 0;
  s.opacity = (el.opacity !== undefined && el.opacity !== null) ? el.opacity : '';
  const sx = el.transform.scale.x || 1;
  const sy = el.transform.scale.y || 1;
  s.transform = `rotate(${el.transform.rotate || 0}deg) scale(${sx},${sy}) skew(${el.transform.skew.x || 0}deg,${el.transform.skew.y || 0}deg)`;
  const p = el.padding;
  if (p && ((p.top|0) || (p.right|0) || (p.bottom|0) || (p.left|0))) {
    s.padding = `${p.top|0}px ${p.right|0}px ${p.bottom|0}px ${p.left|0}px`;
  } else {
    s.padding = '';
  }
  refreshSelectionHandles();
  // Another user may have this element selected — keep their ring tracking.
  queueMicrotask(() => { try { renderPresenceRings(); } catch {} });
}

function buildElementNode(el) {
  const node = document.createElement('div');
  const sel = state.selectedIDs.has(el.id);
  const primary = el.id === state.selectedElID;
  const active = el.id === state.activeContainerID;
  node.className = 'el el-' + el.type
    + (sel ? ' selected' : '')
    + (primary && state.selectedIDs.size > 1 ? ' primary' : '')
    + (active ? ' active-container' : '');
  node.dataset.id = el.id;
  applyElementStyle(node, el);
  switch (el.type) {
    case 'text':   fillText(node, el);   break;
    case 'image':  fillImage(node, el);  break;
    case 'gif':    fillGIF(node, el);    break;
    case 'video':  fillVideo(node, el);  break;
    case 'take':   fillTake(node, el);   break;
    case 'audio':  fillAudio(node, el);  break;
    case 'tts':    fillTTS(node, el);    break;
    case 'shape':  fillShape(node, el);  break;
    case 'code':   fillCode(node, el);   break;
    case 'embed':  fillEmbed(node, el);  break;
    case 'iframe': fillIframe(node, el); break;
    case 'url':    fillURL(node, el);    break;
    case 'input':  fillInput(node, el);  break;
    case 'terminal': fillTerminal(node, el); break;
    case 'mermaid': fillMermaid(node, el); break;
    case 'math':    fillMath(node, el);    break;
    case 'qrcode': fillQRCode(node, el); break;
    case 'chart':  fillChart(node, el);   break;
    case 'container': fillContainer(node, el); break;
    case 'table': fillTable(node, el); break;
    default:       node.textContent = '[unknown:' + el.type + ']';
  }
  node.addEventListener('mousedown', e => onElementMouseDown(e, el));
  if (el.type === 'container') {
    node.addEventListener('dblclick', e => onContainerDoubleClick(e, el));
  }
  // Text inline editing is driven by the manual double-click detector in
  // onElementMouseDown (the native 'dblclick' event is unreliable here because
  // the first click re-renders and replaces the node).
  return node;
}

function fillContainer(node, el) {
  const c = el.content || {};
  if (c.background) {
    if (c.background.color) node.style.backgroundColor = c.background.color;
    if (c.background.image) {
      node.style.backgroundImage = `url('${assetDisplayURL(c.background.image)}')`;
      node.style.backgroundSize = 'cover';
      node.style.backgroundPosition = 'center';
    }
  }
  // Reset flex/text-align so child styling isn't inherited from the container
  // (applyElementStyle sets flex + text-align based on container's own align,
  // which would leak into text children).
  node.style.display = 'block';
  node.style.alignItems = '';
  node.style.justifyContent = '';
  node.style.textAlign = '';
  // overflow defaults to hidden via applyElementStyle; honor clipOverflow=false
  if (c.clipOverflow === false) node.style.overflow = 'visible';
  if (c.shape === 'ellipse') node.style.borderRadius = '50%';
  else node.style.borderRadius = '';
  const children = Array.isArray(c.children) ? c.children : [];
  const sorted = [...children].sort((a, b) => (a.z || 0) - (b.z || 0));
  const sl = state.currentSlide;
  for (const child of sorted) {
    if (child.type === 'container') continue; // defensive: no nesting
    const view = state.showEndState ? collapseElementEndState(sl, child) : applyInitsToElementView(sl, child);
    node.appendChild(buildElementNode(view));
  }
}

function fillTable(node, el) {
  const c = el.content || {};
  // Reset the flex/text-align that applyElementStyle sets — table layout
  // needs the wrapper to be a plain block so the <table> fills it cleanly.
  node.style.display = 'block';
  node.style.alignItems = '';
  node.style.justifyContent = '';
  node.style.textAlign = '';

  const rows = Array.isArray(c.rows) ? c.rows : [];
  const cols = Array.isArray(c.columns) ? c.columns : [];
  const border = c.border || { color: '#cccccc', width: 0 };
  const pad = Number.isFinite(c.cellPadding) ? c.cellPadding : 8;

  const table = document.createElement('table');
  table.style.width = '100%';
  table.style.height = '100%';
  table.style.borderCollapse = 'collapse';
  table.style.tableLayout = 'fixed';
  table.style.fontSize = themeFontSize(c.fontSize);
  if (c.fontFamily) table.style.fontFamily = c.fontFamily;
  if (c.color) table.style.color = c.color;

  if (cols.length) {
    const cg = document.createElement('colgroup');
    for (const col of cols) {
      const co = document.createElement('col');
      if (col && Number.isFinite(col.width) && col.width > 0) {
        co.style.width = col.width + 'px';
      }
      cg.appendChild(co);
    }
    table.appendChild(cg);
  }

  const cellBorder = (border.width > 0)
    ? `${border.width}px solid ${border.color || '#cccccc'}`
    : '';

  // Element-level alignment is applied as the table-wide default for cell
  // content. A per-cell `align` overrides this default.
  const tableHAlign = (el.align?.h === 'center' || el.align?.h === 'right') ? el.align.h : 'left';
  const tableVAlign = el.align?.v === 'middle' ? 'middle' :
                      el.align?.v === 'bottom' ? 'bottom' : 'top';

  const isActive = (ri, ci) =>
    state.activeCell &&
    state.activeCell.tableID === el.id &&
    state.activeCell.row === ri &&
    state.activeCell.col === ci;

  const isActiveContainerCell = (ri, ci) =>
    state.activeContainerCell &&
    state.activeContainerCell.tableID === el.id &&
    state.activeContainerCell.row === ri &&
    state.activeContainerCell.col === ci;

  rows.forEach((row, ri) => {
    const tr = document.createElement('tr');
    if (row && Number.isFinite(row.height) && row.height > 0) {
      tr.style.height = row.height + 'px';
    }
    const isHeader = !!c.headerRow && ri === 0;
    const cells = Array.isArray(row.cells) ? row.cells : [];
    cells.forEach((cell, ci) => {
      const td = document.createElement(isHeader ? 'th' : 'td');
      td.dataset.row = ri;
      td.dataset.col = ci;
      if (cellBorder) td.style.border = cellBorder;
      if (isActive(ri, ci)) td.classList.add('cell-active');

      if (cell && cell.mode === 'container') {
        // Container cell: render children absolutely inside an inner block.
        td.style.padding = '0';
        td.style.verticalAlign = 'top';
        td.style.overflow = 'hidden';
        if (cell.background) td.style.background = cell.background;
        if (isActiveContainerCell(ri, ci)) td.classList.add('container-cell-active');
        const inner = document.createElement('div');
        inner.className = 'el-table-cell-container';
        inner.style.position = 'relative';
        inner.style.width = '100%';
        inner.style.height = '100%';
        inner.style.overflow = (cell.clipOverflow === false) ? 'visible' : 'hidden';
        const children = Array.isArray(cell.elements) ? cell.elements : [];
        const sorted = [...children].sort((a, b) => (a.z || 0) - (b.z || 0));
        const sl = state.currentSlide;
        for (const child of sorted) {
          if (child.type === 'container' || child.type === 'table') continue;
          const view = state.showEndState ? collapseElementEndState(sl, child) : applyInitsToElementView(sl, child);
          inner.appendChild(buildElementNode(view));
        }
        td.appendChild(inner);
        tr.appendChild(td);
        return;
      }

      // Markdown cell.
      td.style.padding = pad + 'px';
      td.style.verticalAlign = (cell && (cell.vAlign === 'top' || cell.vAlign === 'middle' || cell.vAlign === 'bottom'))
        ? cell.vAlign : tableVAlign;
      td.style.overflow = 'hidden';
      td.style.wordWrap = 'break-word';
      td.style.textAlign = (cell && (cell.align === 'center' || cell.align === 'right' || cell.align === 'left'))
        ? cell.align : tableHAlign;
      if (cell && cell.color) td.style.color = cell.color;
      if (cell && cell.background) td.style.background = cell.background;
      if (cell && cell.fontSize) td.style.fontSize = cell.fontSize;
      if (cell && cell.fontFamily) td.style.fontFamily = cell.fontFamily;
      if (isHeader) td.style.fontWeight = '700';
      td.innerHTML = inlineMd((cell && cell.markdown) || '');
      tr.appendChild(td);
    });
    table.appendChild(tr);
  });

  node.appendChild(table);
  // Cell editing is wired via the manual dblclick detector in
  // onElementMouseDown — see lastClick handling. We don't attach a DOM
  // 'dblclick' listener here because re-rendering on the first click would
  // destroy the node before the browser could fire it.

  // Install row/column divider drag-strips after the browser lays out the
  // table so we can read each cell's rendered rect. Strips are absolutely
  // positioned within the table-element wrapper (`node`), overlapping the
  // boundary line so users can grab them. Only shown when the table is the
  // primary selection — keeps the canvas uncluttered otherwise.
  if (state.selectedElID === el.id && handlesAllowedFor(el.id)) {
    requestAnimationFrame(() => installTableDividerStrips(node, table, el));
  }
}

function installTableDividerStrips(wrapper, table, el) {
  if (!wrapper.isConnected || !table.isConnected) return;
  // Remove any leftover strips from a previous render.
  wrapper.querySelectorAll('.tbl-divider').forEach(d => d.remove());

  const c = el.content || {};
  const rows = Array.isArray(c.rows) ? c.rows : [];
  if (!rows.length) return;
  const cols = Array.isArray(c.columns) ? c.columns : [];
  const colCount = cols.length || (rows[0]?.cells?.length || 0);
  const STRIP = 8; // px, hit zone

  // Use offset* properties so coords are in wrapper-local layout pixels —
  // unaffected by the canvas-scaler / element-transform scale chain (which
  // would double-apply if we used getBoundingClientRect).
  const tableLeft = table.offsetLeft;
  const tableTop = table.offsetTop;
  const tableWidth = table.offsetWidth;
  const tableHeight = table.offsetHeight;

  const firstRow = table.querySelector('tr');
  if (!firstRow) return;
  const firstRowCells = firstRow.querySelectorAll('td,th');

  // Column dividers — at the right edge of each cell except the last.
  for (let ci = 0; ci < colCount - 1; ci++) {
    const td = firstRowCells[ci];
    if (!td) continue;
    // td.offsetLeft is relative to its offsetParent (usually the <table>),
    // so add tableLeft to get wrapper-local x.
    const x = tableLeft + td.offsetLeft + td.offsetWidth;
    const strip = document.createElement('div');
    strip.className = 'tbl-divider tbl-divider-col';
    strip.style.cssText = `position:absolute;left:${x - STRIP / 2}px;top:${tableTop}px;width:${STRIP}px;height:${tableHeight}px;z-index:9990;`;
    strip.addEventListener('mousedown', e => startColResize(e, el, ci));
    wrapper.appendChild(strip);
  }

  // Row dividers — at the bottom of each row except the last.
  const trList = table.querySelectorAll('tr');
  for (let ri = 0; ri < rows.length - 1; ri++) {
    const tr = trList[ri];
    if (!tr) continue;
    const y = tableTop + tr.offsetTop + tr.offsetHeight;
    const strip = document.createElement('div');
    strip.className = 'tbl-divider tbl-divider-row';
    strip.style.cssText = `position:absolute;left:${tableLeft}px;top:${y - STRIP / 2}px;width:${tableWidth}px;height:${STRIP}px;z-index:9990;`;
    strip.addEventListener('mousedown', e => startRowResize(e, el, ri));
    wrapper.appendChild(strip);
  }
}

function startColResize(ev, el, ci) {
  ev.stopPropagation();
  ev.preventDefault();
  pushHistory();
  const c = el.content || {};
  if (!Array.isArray(c.columns)) c.columns = [];
  while (c.columns.length <= ci + 1) c.columns.push({});
  // Starting widths come from the live DOM so dragging from an "auto"
  // state pins the current pixel width.
  const td = document.querySelector(`[data-id="${CSS.escape(el.id)}"] td[data-col="${ci}"], [data-id="${CSS.escape(el.id)}"] th[data-col="${ci}"]`);
  const tdNext = document.querySelector(`[data-id="${CSS.escape(el.id)}"] td[data-col="${ci + 1}"], [data-id="${CSS.escape(el.id)}"] th[data-col="${ci + 1}"]`);
  if (!td) return;
  const s = state.scale || 1;
  const startW = td.getBoundingClientRect().width / s;
  const startNextW = tdNext ? tdNext.getBoundingClientRect().width / s : 0;
  const startX = ev.clientX;
  function move(e) {
    const dx = (e.clientX - startX) / s;
    const nw = Math.max(20, Math.round(startW + dx));
    c.columns[ci].width = nw;
    // Pin neighbour too so the table doesn't reflow other columns.
    if (tdNext) {
      const nnw = Math.max(20, Math.round(startNextW - dx));
      c.columns[ci + 1].width = nnw;
    }
    // Inspector rebuilds once on mouseup, not per frame.
    renderCanvasRAF(true);
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    commitDirty();
    renderCanvas();
    renderInspector();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

function startRowResize(ev, el, ri) {
  ev.stopPropagation();
  ev.preventDefault();
  pushHistory();
  const c = el.content || {};
  if (!Array.isArray(c.rows) || !c.rows[ri]) return;
  const tr = document.querySelectorAll(`[data-id="${CSS.escape(el.id)}"] tr`)[ri];
  if (!tr) return;
  const s = state.scale || 1;
  const startH = tr.getBoundingClientRect().height / s;
  const startY = ev.clientY;
  function move(e) {
    const dy = (e.clientY - startY) / s;
    const nh = Math.max(20, Math.round(startH + dy));
    c.rows[ri].height = nh;
    // Inspector rebuilds once on mouseup, not per frame.
    renderCanvasRAF(true);
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    commitDirty();
    renderCanvas();
    renderInspector();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

// activateCell makes the given cell the "active cell" for the inspector.
// All editing of cell content/style happens via the inspector — no inline
// contentEditable. The active cell is highlighted by fillTable.
function activateCell(el, ri, ci) {
  if (!el || el.type !== 'table' || !el.content || !Array.isArray(el.content.rows)) return;
  const row = el.content.rows[ri];
  if (!row || !Array.isArray(row.cells)) return;
  if (!row.cells[ci]) row.cells[ci] = { markdown: '' };
  state.activeCell = { tableID: el.id, row: ri, col: ci };
  renderCanvas();
  renderInspector();
}

function clearActiveCell() {
  if (!state.activeCell) return;
  state.activeCell = null;
  renderCanvas();
  renderInspector();
}

// enterContainerCell switches the editor into "inside cell" mode. While set,
// child elements of the cell become individually selectable on the canvas;
// new + Element drops land in the cell. Mirrors entering a Container element.
function enterContainerCell(tableEl, ri, ci) {
  if (!tableEl || tableEl.type !== 'table') return;
  const cell = tableEl.content?.rows?.[ri]?.cells?.[ci];
  if (!cell || cell.mode !== 'container') return;
  if (!Array.isArray(cell.elements)) cell.elements = [];
  // Mutually exclusive with the other "active" modes.
  state.activeContainerID = null;
  state.activeCell = null;
  state.activeContainerCell = { tableID: tableEl.id, row: ri, col: ci };
  // Drop selection so the cell inspector takes over. Selecting a child of
  // the cell later swaps in the per-element inspector via renderInspector.
  state.selectedElID = null;
  state.selectedIDs = new Set();
  renderCanvas();
  renderInspector();
}

function exitActiveContainerCell() {
  if (!state.activeContainerCell) return;
  state.activeContainerCell = null;
  state.selectedElID = null;
  state.selectedIDs = new Set();
  renderCanvas();
  renderInspector();
}

function onContainerDoubleClick(ev, el) {
  ev.stopPropagation();
  if (el.type !== 'container') return;
  if (state.activeContainerID === el.id) return;
  state.activeContainerID = el.id;
  // Don't carry the container into the next selection — clear so child clicks
  // start fresh.
  state.selectedElID = null;
  state.selectedIDs = new Set();
  renderCanvas();
  renderInspector();
}

function applyElementStyle(node, el) {
  const s = node.style;
  s.position = 'absolute';
  s.left = el.position.x + 'px';
  s.top = el.position.y + 'px';
  s.width = el.size.w + 'px';
  s.height = el.size.h + 'px';
  s.zIndex = el.z || 0;
  s.boxSizing = 'border-box';
  s.overflow = 'hidden';
  s.display = 'flex';
  s.flexDirection = 'column';
  if (el.opacity !== undefined && el.opacity !== null) {
    s.opacity = el.opacity;
  } else {
    s.opacity = '';
  }
  const sx = el.transform.scale.x || 1;
  const sy = el.transform.scale.y || 1;
  s.transform = `rotate(${el.transform.rotate || 0}deg) scale(${sx},${sy}) skew(${el.transform.skew.x || 0}deg,${el.transform.skew.y || 0}deg)`;
  s.transformOrigin = 'center center';
  switch (el.align.h) {
    case 'center': s.textAlign = 'center'; s.alignItems = 'center'; break;
    case 'right':  s.textAlign = 'right';  s.alignItems = 'flex-end'; break;
    default:       s.textAlign = 'left';   s.alignItems = 'flex-start';
  }
  switch (el.align.v) {
    case 'middle': s.justifyContent = 'center'; break;
    case 'bottom': s.justifyContent = 'flex-end'; break;
    default:       s.justifyContent = 'flex-start';
  }
  // Mirror render.go elementStyle: padding before customCSS so customCSS still
  // wins per-property. box-sizing:border-box (set on .el via inline style on
  // the renderer / on the node here implicitly via flex parent) keeps the box
  // size constant.
  const p = el.padding;
  if (p && ((p.top|0) || (p.right|0) || (p.bottom|0) || (p.left|0))) {
    s.padding = `${p.top|0}px ${p.right|0}px ${p.bottom|0}px ${p.left|0}px`;
  } else {
    s.padding = '';
  }
  if (el.customCSS) {
    let css = el.customCSS.trim();
    if (css && !css.endsWith(';')) css += ';';
    node.style.cssText += css;
  }
}

function fillText(node, el) {
  const c = el.content || {};
  const inner = document.createElement('div');
  inner.className = 'el-text-inner';
  inner.style.width = '100%';
  inner.style.wordWrap = 'break-word';
  inner.style.whiteSpace = 'pre-wrap';
  inner.style.fontSize = themeFontSize(c.fontSize);
  if (c.color) inner.style.color = c.color;
  if (c.fontFamily) inner.style.fontFamily = c.fontFamily;
  if (c.bold) inner.style.fontWeight = '700';
  if (c.italic) inner.style.fontStyle = 'italic';

  // Deck variables show their value on the canvas; editing shows the token.
  const md = c.placeholders ? expandDeckVars(c.markdown) : (c.markdown || '');
  if (c.isPlaintext) {
    inner.innerHTML = escHTML(md).replace(/\n/g, '<br>');
  } else {
    inner.innerHTML = inlineMd(md);
    // Walk the freshly-set markdown output for inline math spans and
    // hand each to KaTeX. Matches what the viewer and print pages do
    // so the canvas preview renders the same way users will see it.
    renderInlineMathsIn(inner);
  }

  node.appendChild(inner);
}

// renderInlineMathsIn finds every .el-math-inline span under `root` and
// renders it via KaTeX. Shared by fillText (text element) and any other
// editor surface that paints inlineMd() output. Errors are surfaced
// in the span itself, never thrown.
function renderInlineMathsIn(root) {
  if (!root) return;
  const nodes = root.querySelectorAll('.el-math-inline');
  if (!nodes.length || !needLib('katex')) return;
  nodes.forEach(node => {
    if (node.dataset.wired) return;
    node.dataset.wired = '1';
    renderKatexInto(node, node.textContent || '', node.dataset.displayMode === '1');
  });
}

// renderMathsIn handles BOTH standalone .el-math (placeholder + hidden
// source + render host) and inline .el-math-inline spans under `root`.
// Used by rail thumbnails, which embed full server-rendered HTML.
function renderMathsIn(root) {
  if (!root) return;
  const nodes = root.querySelectorAll('.el-math');
  if (nodes.length && !needLib('katex')) return; // inline ones wait too
  nodes.forEach(node => {
    if (node.dataset.wired) return;
    node.dataset.wired = '1';
    const src = node.querySelector('.el-math-source');
    const host = node.querySelector('.el-math-render');
    if (!src || !host) return;
    renderKatexInto(host, src.textContent || '', node.dataset.displayMode === '1');
  });
  renderInlineMathsIn(root);
}

// renderKatexInto is the single KaTeX call site for the editor. Inline
// vs block-math callers feed it different hosts and flags; everything
// else (throwOnError, macros, output mode) lives here.
function renderKatexInto(host, tex, displayMode) {
  try {
    katex.render(tex, host, {
      displayMode,
      throwOnError: false,
      output: 'html',
      macros: window.KATEX_MACROS || {},
    });
  } catch (err) {
    host.textContent = 'Math error: ' + (err && err.message || err);
    host.style.color = '#c00';
  }
}

function fillImage(node, el) {
  const c = el.content || {};
  const img = document.createElement('img');
  img.src = assetDisplayURL(c.src);
  img.style.width = '100%';
  img.style.height = '100%';
  img.style.objectFit = c.fit || 'contain';
  img.style.display = 'block';
  img.style.pointerEvents = 'none';
  // First time a given source loads, fit the element box to the image's aspect
  // ratio (shrinking within the current box) so it isn't stretched/letterboxed.
  // Keyed by content.fitSrc so it runs once per src and never overrides a later
  // manual resize. Deferred so it never re-enters the in-progress renderCanvas.
  if (c.src && c.fitSrc !== c.src) {
    const fit = () => fitImageElementToRatio(el.id, img.naturalWidth, img.naturalHeight);
    if (img.complete && img.naturalWidth) queueMicrotask(fit);
    else img.addEventListener('load', fit, { once: true });
  }
  node.appendChild(img);
  // Shape clipping: ellipse → border-radius:50% on the wrapper. Only apply
  // when CustomCSS hasn't already set a border-radius (mirrors the renderer's
  // "shape prefix before customCSS" precedence so customCSS still wins).
  if (c.shape === 'ellipse' && !node.style.borderRadius) {
    node.style.borderRadius = '50%';
  }
}

// fillGIF is the same DOM as fillImage; the type just lives separately so
// the toolbar/inspector can label it appropriately.
function fillGIF(node, el) { fillImage(node, el); }

// fitImageElementToRatio reshapes an image/gif element to its loaded image's
// aspect ratio, fitting within the element's current box (keeps the larger
// dimension, shrinks the other) and re-centers. Records content.fitSrc so it
// only runs once per source — later manual resizes are preserved, and changing
// the source re-fits.
function fitImageElementToRatio(id, natW, natH) {
  if (!natW || !natH) return;
  const r = findElementAndOwner(id);
  if (!r) return;
  const el = r.el;
  if (el.type !== 'image' && el.type !== 'gif') return;
  const c = el.content || (el.content = {});
  if (!c.src || c.fitSrc === c.src) return;
  c.fitSrc = c.src;
  const ratio = natW / natH;
  const w = el.size.w, h = el.size.h;
  let nw = w, nh = h;
  if (ratio > w / h) nh = Math.round(w / ratio);   // image wider than box → keep width
  else               nw = Math.round(h * ratio);   // image taller than box → keep height
  if (nw !== w || nh !== h) {
    el.position.x = Math.round(el.position.x + (w - nw) / 2);
    el.position.y = Math.round(el.position.y + (h - nh) / 2);
    el.size.w = nw; el.size.h = nh;
  }
  // The box now matches the image ratio — lock it so corner-resizes keep that
  // ratio (the "Lock w/h ratio" checkbox reflects this). Users can untick it.
  el.lockRatio = true;
  markDirty();
  renderCanvas();
  renderInspector();
}

function fillVideo(node, el) {
  const c = el.content || {};
  const v = document.createElement('video');
  v.src = assetDisplayURL(c.src);
  v.style.width = '100%';
  v.style.height = '100%';
  v.style.objectFit = c.fit || 'contain';
  v.style.display = 'block';
  v.style.background = '#000';
  // In the editor preview we never autoplay (would be jarring); we DO show the
  // first frame using preload="metadata" so the element isn't a black box.
  v.preload = 'metadata';
  v.muted = true;
  if (c.poster) v.poster = assetDisplayURL(c.poster);
  // No native controls in editor; pointer events off so the canvas drag still works.
  v.style.pointerEvents = 'none';
  node.appendChild(v);
}

// fillTake shows a terminal recording's poster frame, rendered server-side by
// go-take (the same frame the viewer shows before playing and print uses).
// The player itself only runs in the viewer: it would fight canvas dragging.
function fillTake(node, el) {
  const c = el.content || {};
  node.style.background = '#121314';
  if (!c.src) {
    node.style.display = 'flex';
    node.style.alignItems = 'center';
    node.style.justifyContent = 'center';
    node.style.color = '#8b8f94';
    node.style.font = '24px ui-monospace, monospace';
    node.textContent = '▶ terminal recording (.take / .cast)';
    return;
  }
  const q = new URLSearchParams({ src: c.src });
  if (c.poster) q.set('poster', c.poster);
  if (c.stopAt) q.set('stopAt', c.stopAt);
  if (c.idleTimeLimit) q.set('idle', String(c.idleTimeLimit));
  const img = document.createElement('img');
  img.src = '/api/take/poster?' + q;
  img.alt = '';
  img.draggable = false;
  img.style.cssText = 'width:100%;height:100%;object-fit:contain;display:block;pointer-events:none';
  img.onerror = () => {
    node.textContent = '⚠ cannot read recording: ' + c.src;
    node.style.color = '#ff7b72';
    node.style.font = '20px ui-monospace, monospace';
    node.style.padding = '12px';
  };
  node.appendChild(img);
}

// takeTimeRow is a time field of a recording element: seconds, m:ss(.s) or
// a marker label typed in, or a marker picked from the select next to it (filled by
// fillTakeMarkers once the recording's markers are known).
function takeTimeRow(id, label, value, placeholder, title) {
  return `
      <label style="margin-top:6px" for="${id}" title="${escAttr(title)}">${label}</label>
      <div class="inline-pick" title="${escAttr(title)}">
        <input type="text" id="${id}" value="${escAttr(value || '')}" placeholder="${escAttr(placeholder)}">
        <select id="${id}-marker" class="c-take-marker" hidden style="max-width:45%">
          <option value="">marker…</option>
        </select>
      </div>`;
}

// takeInfoCache holds GET /api/take/info results per recording and pause cap.
const takeInfoCache = new Map();
let takeMarkerLabels = null; // labels of the inspected recording; null = unknown

function takeInfo(src, idle) {
  const key = src + '\x00' + (idle || 0);
  let p = takeInfoCache.get(key);
  if (!p) {
    const q = new URLSearchParams({ src });
    if (idle) q.set('idle', String(idle));
    p = fetch('/api/take/info?' + q).then(r => r.ok ? r.json() : null).catch(() => null);
    takeInfoCache.set(key, p);
    p.then(info => { if (!info) takeInfoCache.delete(key); });
  }
  return p;
}

function fmtTakeTime(t) {
  const m = Math.floor(t / 60), s = t - m * 60;
  return m + ':' + (s < 10 ? '0' : '') + s.toFixed(1);
}

// fillTakeMarkers loads the markers of the recording c.src into the marker
// selects of the open inspector (and the hint line under them).
async function fillTakeMarkers(c) {
  takeMarkerLabels = null;
  const hint = $('c-take-markers-hint');
  if (hint) hint.textContent = '';
  const info = c.src ? await takeInfo(c.src, c.idleTimeLimit) : null;
  // The inspector may have moved on while the request ran.
  if (!$('c-take-markers-hint') || ($('c-src') && stripAssetPrefix($('c-src').value) !== c.src)) return;
  const markers = (info && info.markers) || [];
  takeMarkerLabels = info ? markers.map(m => m.label) : null;
  document.querySelectorAll('select.c-take-marker').forEach(sel => {
    sel.length = 1;
    for (const m of markers) sel.add(new Option(m.label + '  (' + fmtTakeTime(m.t) + ')', m.label));
    sel.hidden = markers.length === 0;
  });
  if (info) {
    $('c-take-markers-hint').textContent = (markers.length
      ? markers.length + ' marker' + (markers.length > 1 ? 's' : '')
      : 'No markers in this recording (add them with gotake marker or in gotake edit)')
      + ' · length ' + fmtTakeTime(info.duration);
  }
  checkTakeTimes();
}

// TAKE_TIME_RE matches the times render.TakeSeconds parses: seconds,
// minutes:seconds or hours:minutes:seconds, each part a decimal.
const TAKE_TIME_RE = /^(\d+\.?\d*|\.\d+)(:(\d+\.?\d*|\.\d+))*$/;

// checkTakeTimes flags time fields holding neither a time nor a marker of
// the recording (the player would ignore them; the poster falls back to the end).
function checkTakeTimes() {
  for (const id of ['c-start-at', 'c-stop-at', 'c-poster']) {
    const f = $(id);
    if (!f) continue;
    const v = f.value.trim();
    const lower = v.toLowerCase();
    const bad = v !== '' && !TAKE_TIME_RE.test(v) && takeMarkerLabels !== null
      && !takeMarkerLabels.some(l => l === v || l.toLowerCase() === lower);
    f.style.outline = bad ? '2px solid #e5534b' : '';
    f.title = bad ? 'No marker "' + v + '" in this recording' : '';
  }
}

// audioDisplayMode mirrors render.go's audioDisplay() so the editor preview
// matches what the viewer renders. Legacy `hidden:true` maps to "invisible".
function audioDisplayMode(c) {
  if (c.hidden) return 'invisible';
  if (c.display === 'button' || c.display === 'icon' || c.display === 'invisible') return c.display;
  return 'bar';
}

function fillAudio(node, el) {
  const c = el.content || {};
  const mode = audioDisplayMode(c);
  if (mode === 'invisible') {
    // Audio in DOM but no UI in the viewer. In the editor we still need
    // something to click on, so render a placeholder badge.
    const badge = document.createElement('div');
    badge.style.width = '100%';
    badge.style.height = '100%';
    badge.style.display = 'flex';
    badge.style.alignItems = 'center';
    badge.style.justifyContent = 'center';
    badge.style.gap = '6px';
    badge.style.fontFamily = 'system-ui, sans-serif';
    badge.style.fontSize = '13px';
    badge.style.color = '#666';
    badge.style.background = 'repeating-linear-gradient(45deg, #f4f4f4, #f4f4f4 6px, #ececec 6px, #ececec 12px)';
    badge.style.border = '1px dashed #bbb';
    badge.style.boxSizing = 'border-box';
    badge.style.pointerEvents = 'none';
    badge.textContent = '🔈 invisible audio';
    node.appendChild(badge);
    return;
  }
  if (mode === 'button' || mode === 'icon') {
    // Match the viewer's widget shape so the canvas preview is accurate.
    const widget = document.createElement('div');
    widget.className = 'audio-widget audio-widget-' + mode;
    widget.dataset.state = 'paused';
    widget.style.pointerEvents = 'none';
    node.appendChild(widget);
    return;
  }
  // mode === 'bar'
  const a = document.createElement('audio');
  a.src = assetDisplayURL(c.src);
  a.controls = true;
  a.style.width = '100%';
  a.style.height = '100%';
  a.style.display = 'block';
  a.style.pointerEvents = 'none';
  node.appendChild(a);
}

// ttsDisplayMode mirrors render.go's ttsDisplay(). Default is "button".
function ttsDisplayMode(c) {
  if (c.display === 'icon' || c.display === 'invisible') return c.display;
  return 'button';
}

// fillTTS paints the canvas preview for a TTS element. Like audio's
// "invisible" mode, we never actually speak — that would be obnoxious in
// the editor. The preview is just the widget shape (or a placeholder for
// the invisible variant).
function fillTTS(node, el) {
  const c = el.content || {};
  const mode = ttsDisplayMode(c);
  if (mode === 'invisible') {
    const badge = document.createElement('div');
    badge.style.width = '100%';
    badge.style.height = '100%';
    badge.style.display = 'flex';
    badge.style.alignItems = 'center';
    badge.style.justifyContent = 'center';
    badge.style.gap = '6px';
    badge.style.fontFamily = 'system-ui, sans-serif';
    badge.style.fontSize = '13px';
    badge.style.color = '#666';
    badge.style.background = 'repeating-linear-gradient(45deg, #f4f4f4, #f4f4f4 6px, #ececec 6px, #ececec 12px)';
    badge.style.border = '1px dashed #bbb';
    badge.style.boxSizing = 'border-box';
    badge.style.pointerEvents = 'none';
    badge.textContent = '💬 invisible tts';
    node.appendChild(badge);
    return;
  }
  const widget = document.createElement('div');
  widget.className = 'tts-widget tts-widget-' + mode;
  widget.dataset.state = 'paused';
  widget.style.pointerEvents = 'none';
  node.appendChild(widget);
}

// Polygon point definitions in a 0..100 viewBox; kept in sync with render.go.
const SHAPE_POLYGONS = {
  'triangle':      '50,0 100,100 0,100',
  'diamond':       '50,0 100,50 50,100 0,50',
  'pentagon':      '50,0 100,38 82,100 18,100 0,38',
  'hexagon':       '25,0 75,0 100,50 75,100 25,100 0,50',
  'octagon':       '30,0 70,0 100,30 100,70 70,100 30,100 0,70 0,30',
  'star':          '50,0 61,35 98,35 68,57 79,91 50,70 21,91 32,57 2,35 39,35',
  'arrow-right':   '0,30 60,30 60,10 100,50 60,90 60,70 0,70',
  'arrow-left':    '100,30 40,30 40,10 0,50 40,90 40,70 100,70',
  'arrow-up':      '30,100 30,40 10,40 50,0 90,40 70,40 70,100',
  'arrow-down':    '30,0 30,60 10,60 50,100 90,60 70,60 70,0',
  'parallelogram': '20,0 100,0 80,100 0,100',
  'trapezoid':     '20,0 80,0 100,100 0,100',
  'cross':         '35,0 65,0 65,35 100,35 100,65 65,65 65,100 35,100 35,65 0,65 0,35 35,35',
  'chevron-right': '0,0 50,0 100,50 50,100 0,100 50,50',
};
const HEART_PATH = 'M50,90 C50,90 10,60 10,35 C10,18 22,8 35,8 C42,8 47,12 50,18 C53,12 58,8 65,8 C78,8 90,18 90,35 C90,60 50,90 50,90 Z';

// Shared list of shape variants — used by the shape inspector dropdown and the
// toolbar's Shape quick-pick menu so they never drift apart.
const SHAPE_TYPES = [
  ['rect', 'Rectangle'], ['ellipse', 'Ellipse'], ['line', 'Line'],
  ['triangle', 'Triangle'], ['diamond', 'Diamond'],
  ['pentagon', 'Pentagon'], ['hexagon', 'Hexagon'], ['octagon', 'Octagon'],
  ['star', 'Star'], ['heart', 'Heart'],
  ['arrow-right', 'Arrow →'], ['arrow-left', 'Arrow ←'],
  ['arrow-up', 'Arrow ↑'], ['arrow-down', 'Arrow ↓'],
  ['chevron-right', 'Chevron'], ['cross', 'Cross/Plus'],
  ['parallelogram', 'Parallelogram'], ['trapezoid', 'Trapezoid'],
];

// shapePreviewSVG returns inline SVG markup for a shape thumbnail. Mirrors
// fillShape() so the picker preview matches the shape that gets created.
function shapePreviewSVG(shape, fill = '#3366ff') {
  const open = '<svg viewBox="0 0 100 100" preserveAspectRatio="xMidYMid meet">';
  if (shape === 'ellipse') return `${open}<ellipse cx="50" cy="50" rx="48" ry="48" fill="${fill}"/></svg>`;
  if (shape === 'line')    return `${open}<line x1="6" y1="50" x2="94" y2="50" stroke="${fill}" stroke-width="10" stroke-linecap="round"/></svg>`;
  if (shape === 'heart')   return `${open}<path d="${HEART_PATH}" fill="${fill}"/></svg>`;
  if (SHAPE_POLYGONS[shape]) return `${open}<polygon points="${SHAPE_POLYGONS[shape]}" fill="${fill}"/></svg>`;
  return `${open}<rect x="3" y="3" width="94" height="94" rx="12" fill="${fill}"/></svg>`;
}

// ───────────────────────── Line shape geometry ──────────────────────────────
//
// A line is a `shape` element whose real geometry is the two endpoints in
// content.from / content.to (owner-local coords). Element position/size are
// kept in sync as the padded bounding box so selection, z-order and save work
// like any other element; transform is forced to identity. See model.go.

function isLine(el) {
  return !!el && el.type === 'shape' && el.content && el.content.shape === 'line';
}

// Padding around the endpoint bbox so stroke caps and arrowheads aren't clipped
// by the element box (which has overflow:hidden). Must match render.go's effect
// (the editor bakes this into the saved box; the renderer just reads it).
function lineMargin(c) {
  const sw = c.strokeWidth || 6;
  return Math.ceil(sw / 2) + ((c.startArrow || c.endArrow) ? 4 * sw : 2);
}

// recomputeLineBox derives element.position/size from the endpoints and resets
// the transform. Call after any change to from/to, stroke width, or arrows.
function recomputeLineBox(el) {
  const c = el.content;
  if (!c || !c.from || !c.to) return;
  const M = lineMargin(c);
  const minX = Math.min(c.from.x, c.to.x), minY = Math.min(c.from.y, c.to.y);
  const maxX = Math.max(c.from.x, c.to.x), maxY = Math.max(c.from.y, c.to.y);
  el.position = { x: Math.round(minX - M), y: Math.round(minY - M) };
  el.size = {
    w: Math.max(1, Math.round(maxX - minX + 2 * M)),
    h: Math.max(1, Math.round(maxY - minY + 2 * M)),
  };
  el.transform = { scale: { x: 1, y: 1 }, rotate: 0, skew: { x: 0, y: 0 } };
}

// lineLocalPoints returns the endpoints relative to the element box top-left
// (the coordinate space the line SVG draws in).
function lineLocalPoints(el) {
  const c = el.content, p = el.position;
  return { x1: c.from.x - p.x, y1: c.from.y - p.y, x2: c.to.x - p.x, y2: c.to.y - p.y };
}

// elementAnchorPoints returns the snap targets a line endpoint can bind to, in
// the element's owner-local space. The points lie on the element's actual
// outline, not its bounding box: polygons expose their vertices + edge
// midpoints, ellipses expose points on the curve, and rectangular elements
// (rect shapes, text, image, table, …) expose the 8 box points. The center
// ("c") is always available. Anchor names are stable for a given shape so a
// stored bind re-resolves to the same point after a move/resize.
//
// If the target is rotated, the points are rotated about its center (matching
// the CSS transform-origin:center) so anchors track the visible outline.
function elementAnchorPoints(el) {
  const p = visiblePos(el), s = visibleSize(el);
  const x = p.x, y = p.y, w = s.w, h = s.h;
  const deg = (el.transform && el.transform.rotate) || 0;
  const cx = x + w / 2, cy = y + h / 2;
  const cos = Math.cos(deg * Math.PI / 180), sin = Math.sin(deg * Math.PI / 180);
  const pts = {};
  const add = (name, fx, fy) => {       // fx,fy in 0..1 of the unrotated box
    let px = x + fx * w, py = y + fy * h;
    if (deg) {
      const ox = px - cx, oy = py - cy;
      px = cx + ox * cos - oy * sin;
      py = cy + ox * sin + oy * cos;
    }
    pts[name] = { x: px, y: py };
  };
  add('c', 0.5, 0.5);

  if (el.type === 'shape' && el.content) {
    const shape = el.content.shape;
    if (shape === 'ellipse') {
      // Points on the ellipse every 22.5°. The 8 cardinal/diagonal positions
      // keep their familiar names (so old binds resolve); the in-between points
      // are named p<deg>.
      const named = { 0: 'e', 45: 'se', 90: 's', 135: 'sw', 180: 'w', 225: 'nw', 270: 'n', 315: 'ne' };
      for (let a = 0; a < 360; a += 22.5) {
        const r = a * Math.PI / 180;
        add(named[a] || ('p' + a), 0.5 + 0.5 * Math.cos(r), 0.5 + 0.5 * Math.sin(r));
      }
      return pts;
    }
    if (shape === 'heart') {
      // A few characteristic points on the heart outline (viewBox 0..100).
      add('s', 0.50, 0.90); add('nw', 0.275, 0.13); add('ne', 0.725, 0.13);
      add('w', 0.10, 0.35); add('e', 0.90, 0.35);
      return pts;
    }
    const poly = SHAPE_POLYGONS[shape];
    if (poly) {
      const verts = poly.trim().split(/\s+/).map(pair => pair.split(',').map(Number));
      for (let i = 0; i < verts.length; i++) {
        const [vx, vy] = verts[i];
        const [nx, ny] = verts[(i + 1) % verts.length];
        add('v' + i, vx / 100, vy / 100);                          // vertex
        add('a' + i, (vx * 3 + nx) / 400, (vy * 3 + ny) / 400);    // 25% along edge
        add('m' + i, (vx + nx) / 200, (vy + ny) / 200);            // edge midpoint
        add('b' + i, (vx + nx * 3) / 400, (vy + ny * 3) / 400);    // 75% along edge
      }
      return pts;
    }
    // rect / rounded-rect / unknown → fall through to box anchors.
  }
  add('nw', 0, 0);   add('n', 0.5, 0);   add('ne', 1, 0);
  add('w', 0, 0.5);                       add('e', 1, 0.5);
  add('sw', 0, 1);   add('s', 0.5, 1);   add('se', 1, 1);
  // Quarter points along each edge (between the midpoint and the corners).
  add('n1', 0.25, 0); add('n3', 0.75, 0);
  add('s1', 0.25, 1); add('s3', 0.75, 1);
  add('w1', 0, 0.25); add('w3', 0, 0.75);
  add('e1', 1, 0.25); add('e3', 1, 0.75);
  return pts;
}

// reflowLines resolves every bound line endpoint to its target's live anchor
// point, then re-fits the line box. Called at the top of renderCanvas so bound
// lines follow their shapes during drag/resize. Bindings resolve within the
// same owner array; a missing target drops the bind (line stays put).
function reflowLines() {
  const sl = state.currentSlide;
  if (!sl) return;
  const owners = [sl.elements];
  for (const e of sl.elements) {
    if (e.type === 'container') owners.push(containerChildren(e));
    else if (e.type === 'table') for (const cc of tableContainerCells(e)) owners.push(cc.elements);
  }
  for (const owner of owners) {
    // id → element, built lazily: only owners with a bound endpoint pay for
    // it, and then once rather than one linear search per endpoint.
    let byID = null;
    for (const el of owner) {
      if (!isLine(el)) continue;
      for (const key of ['from', 'to']) {
        const pt = el.content[key];
        if (!pt || !pt.bind) continue;
        if (!byID) {
          byID = new Map();
          // First occurrence wins, matching the Array.find this replaced.
          for (const t of owner) if (!byID.has(t.id)) byID.set(t.id, t);
        }
        const target = pt.bind.elementId !== el.id ? byID.get(pt.bind.elementId) : null;
        if (!target) { delete pt.bind; continue; }
        const a = elementAnchorPoints(target)[pt.bind.anchor];
        if (a) { pt.x = a.x; pt.y = a.y; }
      }
      recomputeLineBox(el);
    }
  }
}

// initLineContent turns a shape element into a line between two points, setting
// sensible line defaults and clearing box-shape fields. Used on creation and
// when the inspector switches an existing shape to "line".
function initLineContent(el, fromPt, toPt) {
  const c = el.content;
  c.shape = 'line';
  if (!c.stroke) c.stroke = '#3366ff';
  if (!c.strokeWidth) c.strokeWidth = 6;
  c.from = { x: Math.round(fromPt.x), y: Math.round(fromPt.y) };
  c.to   = { x: Math.round(toPt.x),   y: Math.round(toPt.y) };
  delete c.fill; delete c.radius; delete c.image; delete c.imageFit;
  el.lockRatio = false;
  recomputeLineBox(el);
}

// nudgeEl moves an element by a delta for arrow-key nudging: lines translate
// their endpoints (via moveElementBy); other elements shift their base position
// directly (preserving the long-standing nudge behavior).
function nudgeEl(el, dx, dy) {
  if (window.Timeline && Timeline.momentNudge(el, dx, dy)) return;
  if (isLine(el)) moveElementBy(el, dx, dy);
  else { el.position.x += dx; el.position.y += dy; }
}

// moveElementBy translates an element. Lines move both endpoints (and detach
// any bindings, since the user is repositioning the whole line by hand); other
// elements move their visible position.
function moveElementBy(el, dx, dy) {
  if (isLine(el)) {
    const c = el.content;
    if (c.from) { c.from.x += dx; c.from.y += dy; delete c.from.bind; }
    if (c.to)   { c.to.x += dx;   c.to.y += dy;   delete c.to.bind; }
    recomputeLineBox(el);
  } else {
    const p = visiblePos(el);
    writeVisiblePos(el, p.x + dx, p.y + dy);
  }
}

// fillLine draws a line shape from its endpoints (local coords) with optional
// arrowheads. The SVG markup matches render.go's line output so the editor and
// viewer/print render identically.
function fillLine(node, el) {
  const c = el.content || {};
  if (!c.from || !c.to) return;
  const { x1, y1, x2, y2 } = lineLocalPoints(el);
  const w = el.size.w, h = el.size.h;
  const stroke = c.stroke || '#000';
  const sw = c.strokeWidth || 6;
  const uid = 'ln-' + (el.id || 'x');
  // Arrowhead: a small triangle sized in strokeWidth units, so it scales with
  // the line weight. lineMargin() reserves room for it in the element box.
  const marker = (id, orient) =>
    `<marker id="${id}" markerWidth="4" markerHeight="4" refX="3.5" refY="2" orient="${orient}" markerUnits="strokeWidth"><path d="M0,0 L4,2 L0,4 z" fill="${stroke}"/></marker>`;
  let defs = '', mStart = '', mEnd = '';
  if (c.startArrow) { defs += marker(uid + '-s', 'auto-start-reverse'); mStart = ` marker-start="url(#${uid}-s)"`; }
  if (c.endArrow)   { defs += marker(uid + '-e', 'auto');               mEnd   = ` marker-end="url(#${uid}-e)"`; }
  node.innerHTML =
    `<svg width="100%" height="100%" viewBox="0 0 ${w} ${h}" preserveAspectRatio="none" style="overflow:visible;pointer-events:none">`
    + (defs ? `<defs>${defs}</defs>` : '')
    + `<line x1="${x1}" y1="${y1}" x2="${x2}" y2="${y2}" stroke="${stroke}" stroke-width="${sw}" stroke-linecap="round"${mStart}${mEnd}/>`
    + `</svg>`;
}

function fillShape(node, el) {
  const c = el.content || {};
  if (c.shape === 'line') { fillLine(node, el); return; }
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('width', '100%');
  svg.setAttribute('height', '100%');
  svg.setAttribute('preserveAspectRatio', 'none');
  svg.style.pointerEvents = 'none';
  let shape;
  if (c.shape === 'ellipse') {
    shape = document.createElementNS('http://www.w3.org/2000/svg', 'ellipse');
    shape.setAttribute('cx', '50%');
    shape.setAttribute('cy', '50%');
    shape.setAttribute('rx', '50%');
    shape.setAttribute('ry', '50%');
  } else if (c.shape === 'line') {
    shape = document.createElementNS('http://www.w3.org/2000/svg', 'line');
    shape.setAttribute('x1', '0');
    shape.setAttribute('y1', '50%');
    shape.setAttribute('x2', '100%');
    shape.setAttribute('y2', '50%');
  } else if (c.shape === 'heart') {
    svg.setAttribute('viewBox', '0 0 100 100');
    shape = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    shape.setAttribute('d', HEART_PATH);
  } else if (SHAPE_POLYGONS[c.shape]) {
    svg.setAttribute('viewBox', '0 0 100 100');
    shape = document.createElementNS('http://www.w3.org/2000/svg', 'polygon');
    shape.setAttribute('points', SHAPE_POLYGONS[c.shape]);
  } else {
    shape = document.createElementNS('http://www.w3.org/2000/svg', 'rect');
    shape.setAttribute('x', '0');
    shape.setAttribute('y', '0');
    shape.setAttribute('width', '100%');
    shape.setAttribute('height', '100%');
    if (c.radius) {
      shape.setAttribute('rx', String(c.radius));
      shape.setAttribute('ry', String(c.radius));
    }
  }
  // Image fill via <pattern> — mirrors render.go shapeFillAttr. Lines have no
  // fill area so the image is ignored there even if set.
  let fillVal;
  if (c.image && c.shape !== 'line') {
    const patID = 'pat-' + (el.id || 'x');
    const defs = document.createElementNS('http://www.w3.org/2000/svg', 'defs');
    const pat  = document.createElementNS('http://www.w3.org/2000/svg', 'pattern');
    pat.setAttribute('id', patID);
    pat.setAttribute('patternUnits', 'objectBoundingBox');
    pat.setAttribute('patternContentUnits', 'objectBoundingBox');
    pat.setAttribute('width', '1');
    pat.setAttribute('height', '1');
    const img = document.createElementNS('http://www.w3.org/2000/svg', 'image');
    img.setAttributeNS('http://www.w3.org/1999/xlink', 'href', assetDisplayURL(c.image));
    img.setAttribute('href', assetDisplayURL(c.image));
    img.setAttribute('x', '0');
    img.setAttribute('y', '0');
    img.setAttribute('width', '1');
    img.setAttribute('height', '1');
    img.setAttribute('preserveAspectRatio', c.imageFit === 'contain' ? 'xMidYMid meet' : 'xMidYMid slice');
    pat.appendChild(img);
    defs.appendChild(pat);
    svg.appendChild(defs);
    fillVal = 'url(#' + patID + ')';
  } else {
    fillVal = c.fill || (c.shape === 'line' ? 'none' : '#cccccc');
  }
  shape.setAttribute('fill', fillVal);
  shape.setAttribute('stroke', c.stroke || (c.shape === 'line' ? '#000' : 'none'));
  shape.setAttribute('stroke-width', String(c.strokeWidth || (c.shape === 'line' ? 2 : 0)));
  svg.appendChild(shape);
  node.appendChild(svg);
}

function fillCode(node, el) {
  const c = el.content || {};
  if (c.file) node.dataset.file = c.file;
  if (c.startLine) node.dataset.startLine = c.startLine;
  if (c.lines) node.dataset.lines = c.lines;
  if (c.dynamic) node.dataset.dynamic = '1';
  if (c.editable) node.dataset.editable = '1';
  // Per-element theme override. Mirrors render.go: only emit the scope class
  // when it actually differs from the deck-wide theme so we don't load a
  // redundant scoped copy of the same stylesheet.
  const deckTheme = state.deck?.theme?.codeTheme || '';
  const safeTheme = (c.theme || '').replace(/[^A-Za-z0-9_-]/g, '');
  if (safeTheme && safeTheme !== deckTheme) {
    node.classList.add('code-theme-' + safeTheme);
    if (window.SlidesPrismScoped) {
      window.SlidesPrismScoped.loadScopedTheme(safeTheme);
    }
  }
  const pre = document.createElement('pre');
  pre.style.margin = '0';
  pre.style.width = '100%';
  pre.style.height = '100%';
  if (c.background) {
    pre.style.background = c.background;
    if (c.background === '#f8f9fa' || c.background === '#ffffff' || c.background === 'transparent') {
      pre.style.color = '#24292e';
    } else {
      pre.style.color = '#f0f0f0';
    }
  }
  pre.style.padding = '16px';
  pre.style.boxSizing = 'border-box';
  pre.style.overflow = 'auto';
  if (c.hideScrollbarX) pre.classList.add('hide-scroll-x');
  if (c.hideScrollbarY) pre.classList.add('hide-scroll-y');
  pre.style.fontFamily = (c.fontFamily || '"Liberation Mono", ui-monospace, SFMono-Regular, Menlo, monospace') + ', "Noto Color Emoji"';
  pre.style.fontSize = themeFontSize(c.fontSize);
  // Re-assert text-align on the pre: Prism stylesheets set text-align:left
  // on pre[class*="language-"] which would otherwise win over parent
  // inheritance when align.h is center/right. Mirrors render.go.
  switch (el.align && el.align.h) {
    case 'center': pre.style.textAlign = 'center'; break;
    case 'right':  pre.style.textAlign = 'right';  break;
    default:       pre.style.textAlign = 'left';
  }
  const code = document.createElement('code');
  const lang = c.language || 'plaintext';
  code.className = 'language-' + lang;
  pre.appendChild(code);
  node.appendChild(pre);

  // Copy-to-clipboard button preview. Visual only on the canvas (pointer-events
  // off so it never hijacks element drag); the viewer wires the real click.
  if (c.copy) {
    node.dataset.copy = '1';
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'el-code-copy';
    btn.textContent = 'Copy';
    btn.style.pointerEvents = 'none';
    node.appendChild(btn);
  }
  for (const t of (state.currentSlide?.elements || [])) {
    const tc = t.content || {};
    if (t.type === 'terminal' && tc.runButtonOnCode && tc.commandFromCodeId === el.id) drawRunButton(node, t, el);
  }

  // Scroll the box to its bottom on load when requested, so the tail of a long
  // snippet is visible. Deferred a frame so Prism layout settles first. Mirrors
  // wireScrollToEnd in the viewer.
  const scrollEnd = () => {
    if (!c.scrollToEnd) return;
    requestAnimationFrame(() => { pre.scrollTop = pre.scrollHeight; });
  };

  if (c.dynamic && c.file) {
    code.textContent = 'Loading...';
    api.file(c.file).then(text => {
      let lines = text.split('\n');
      let start = (c.startLine || 1) - 1;
      if (start < 0) start = 0;
      if (start < lines.length) {
        let end = lines.length;
        if (c.lines > 0 && start + c.lines < end) {
          end = start + c.lines;
        }
        code.textContent = lines.slice(start, end).join('\n');
      } else {
        code.textContent = '';
      }
      if (window.Prism) Prism.highlightElement(code);
      scrollEnd();
    }).catch(e => {
      code.textContent = 'Error reading file: ' + e.message;
    });
  } else {
    code.textContent = c.source || '';
    if (window.Prism) Prism.highlightElement(code);
    scrollEnd();
  }
}

function fillEmbed(node, el) {
  const c = el.content || {};
  const f = document.createElement('iframe');
  f.setAttribute('sandbox', '');
  f.setAttribute('srcdoc', c.html || '');
  f.style.width = '100%';
  f.style.height = '100%';
  f.style.border = '0';
  f.style.pointerEvents = 'none';
  node.appendChild(f);
}

// fillIframe paints the editor-canvas preview of the new iframe/object/
// embed element. Mirrors render/render.go but disables pointer events
// so dragging the element on the canvas doesn't get hijacked by the
// embedded page. The full URL is loaded — the editor canvas is the
// authentic preview.
function fillIframe(node, el) {
  const c = el.content || {};
  const url = (c.url || '').trim();
  if (!url) {
    const ph = document.createElement('div');
    ph.style.cssText = 'width:100%;height:100%;display:flex;align-items:center;justify-content:center;color:#888;background:#1a1a1a;font:14px system-ui;';
    ph.textContent = 'No URL set';
    node.appendChild(ph);
    return;
  }
  const tag = (c.renderAs === 'object' || c.renderAs === 'embed') ? c.renderAs : 'iframe';
  const f = document.createElement(tag);
  // Scheme allowlist + default sandbox mirror render/render.go renderIframe.
  const safeUrl = Slides.md.safeFrameURL(url);
  if (tag === 'iframe') {
    f.setAttribute('src', safeUrl);
    const sb = (c.sandbox || '').trim()
      || 'allow-scripts allow-same-origin allow-forms allow-popups allow-presentation';
    if (sb.toLowerCase() !== 'none') f.setAttribute('sandbox', sb);
    if (c.allowFullscreen) f.setAttribute('allowfullscreen', '');
    if (c.referrerPolicy) f.setAttribute('referrerpolicy', c.referrerPolicy);
  } else if (tag === 'object') {
    f.setAttribute('data', safeUrl);
    if (c.type) f.setAttribute('type', c.type);
  } else { // embed
    f.setAttribute('src', safeUrl);
    if (c.type) f.setAttribute('type', c.type);
  }
  f.style.width = '100%';
  f.style.height = '100%';
  f.style.border = '0';
  f.style.pointerEvents = 'none';
  node.appendChild(f);
}

// Mermaid rendering is shared with the viewer/presenter/print page via
// /static/mermaid-render.js (fonts gating, config, gantt fit-to-box), so the
// canvas and rail thumbs show exactly what the audience and the export get.
// Process server-rendered mermaid elements (used by rail thumbs which embed
// the same HTML the viewer/print page receives).
function renderMermaidsIn(root) {
  if (!root || !root.querySelector('.el-mermaid') || !needLib('mermaid')) return;
  window.SlidesMermaid.wire(root, 'mermaid-');
}

function renderMermaidInto(host, source, theme) {
  if (!needLib('mermaid')) {
    host.textContent = 'Loading…';
    return;
  }
  window.SlidesMermaid.render(host, source || '', theme, 'mermaid-');
}

function fillMermaid(node, el) {
  const c = el.content || {};
  if (c.background) node.style.background = c.background;
  const host = document.createElement('div');
  host.className = 'el-mermaid-render';
  host.style.width = '100%';
  host.style.height = '100%';
  host.style.display = 'flex';
  host.style.alignItems = 'center';
  host.style.justifyContent = 'center';
  host.style.overflow = 'hidden';
  host.style.pointerEvents = 'none';
  node.appendChild(host);
  renderMermaidInto(host, c.source, mermaidOptions(c));
}

// mermaidOptions mirrors model.MermaidOptions: element value > deck
// theme.mermaid* > built-in (empty look/layout left to mermaid-render.js).
function mermaidOptions(c) {
  const t = state.deck?.theme || {};
  return {
    theme: c.theme || t.mermaidTheme || 'default',
    look: c.look || t.mermaidLook || '',
    layout: c.layout || t.mermaidLayout || '',
  };
}

// Choices for the mermaid theme / look / layout pickers. The empty value is
// the inherit sentinel: "Deck default" on an element, "Default" on the deck.
const MERMAID_THEMES = ['default', 'dark', 'forest', 'neutral', 'base', 'neo', 'neo-dark', 'redux', 'redux-dark', 'redux-color', 'redux-dark-color'];
const MERMAID_LOOKS = [
  { value: 'classic', label: 'Classic' },
  { value: 'neo', label: 'Neo' },
  { value: 'handDrawn', label: 'Hand-drawn' },
];
const MERMAID_LAYOUTS = [
  { value: 'dagre', label: 'Dagre' },
  { value: 'elk', label: 'ELK' },
  { value: 'elk.mrtree', label: 'ELK tree' },
  { value: 'elk.stress', label: 'ELK stress' },
  { value: 'elk.force', label: 'ELK force' },
  { value: 'elk.radial', label: 'ELK radial' },
];

// mermaidOptionsHTML builds <option> markup; `inheritLabel` names the empty
// sentinel option. A stored value missing from the list (set via the API or
// frontmatter-era decks) is kept as an extra option so it isn't dropped.
function mermaidOptionsHTML(list, selected, inheritLabel) {
  const items = list.map(o => typeof o === 'string' ? { value: o, label: o } : o);
  const sel = selected || '';
  if (sel && !items.some(o => o.value === sel)) items.push({ value: sel, label: sel });
  let html = `<option value="" ${sel === '' ? 'selected' : ''}>${escHTML(inheritLabel)}</option>`;
  for (const o of items) {
    html += `<option value="${escAttr(o.value)}" ${sel === o.value ? 'selected' : ''}>${escHTML(o.label)}</option>`;
  }
  return html;
}

// mathEffectiveColor / mathEffectiveBackground return what an unset
// math color / background actually resolves to at render time, so the
// inspector swatch matches what the user sees on the canvas. The color
// cascade is: deck.theme.color > '#222' (matches the text-element
// default). Background falls through to the slide's own background,
// then to the deck theme background, then white.
function mathEffectiveColor() {
  const t = (state.deck && state.deck.theme) || {};
  return /^#[0-9a-fA-F]{3,6}$/.test(t.color || '') ? t.color : '#222222';
}
function mathEffectiveBackground() {
  const sl = state.currentSlide;
  const slBg = (sl && sl.background && sl.background.color) || '';
  if (/^#[0-9a-fA-F]{3,6}$/.test(slBg)) return slBg;
  const t = (state.deck && state.deck.theme) || {};
  return /^#[0-9a-fA-F]{3,6}$/.test(t.background || '') ? t.background : '#ffffff';
}

// fillMath paints the editor-canvas live preview of a math element via
// KaTeX. Synchronous (no Promise) so subsequent canvas measurement
// (drag handles, bounding boxes) sees the rendered output immediately
// — unlike the mermaid path which has to await mermaid.render().
//
// Honors the same content-level styling the renderer applies in
// render.go (FontSize / Color / Background) so the canvas matches
// the viewer output exactly. Vertical alignment uses justify-content
// on the wrapping node (element.align.v); horizontal alignment is
// already applied as text-align on the wrapper.
function fillMath(node, el) {
  const c = el.content || {};
  // Element-local > deck theme > built-in 64px default. Matches the
  // server-side cascade in render/render.go renderMath().
  const deckFS = (state.deck && state.deck.theme && state.deck.theme.fontSize) || '';
  node.style.fontSize = c.fontSize || deckFS || '64px';
  if (c.color)      node.style.color      = c.color;
  if (c.background) node.style.background = c.background;
  const v = (el.align && el.align.v) || '';
  node.style.justifyContent =
    v === 'middle' ? 'center' :
    v === 'bottom' ? 'flex-end' : 'flex-start';

  const host = document.createElement('div');
  host.className = 'el-math-render';
  host.style.cssText = 'width:100%;overflow:hidden;pointer-events:none;';
  node.appendChild(host);
  if (!needLib('katex')) { host.textContent = 'Loading…'; host.style.color = '#888'; return; }
  try {
    katex.render(c.latex || '', host, {
      displayMode: !!c.displayMode,
      throwOnError: false,
      output: 'html',
      macros: window.KATEX_MACROS || {},
    });
  } catch (err) {
    host.textContent = 'Math error: ' + (err && err.message || err);
    host.style.color = '#c00';
  }
}

function renderQRCodeInto(host, text, opts) {
  if (!needLib('qrcode')) {
    host.textContent = 'Loading…';
    return;
  }
  const ec = (opts && opts.ec) || 'M';
  const bg = (opts && opts.bg) || '#ffffff';
  const fg = (opts && opts.fg) || '#000000';
  const margin = opts && Number.isFinite(opts.margin) ? opts.margin : 1;
  host.innerHTML = '';
  const data = (text == null || text === '') ? ' ' : text;
  try {
    const qr = qrcode(0, ec);
    qr.addData(data);
    qr.make();
    const svgStr = qr.createSvgTag({ cellSize: 1, margin, scalable: true });
    host.innerHTML = svgStr;
    const svg = host.querySelector('svg');
    if (svg) {
      svg.style.width = '100%';
      svg.style.height = '100%';
      svg.style.display = 'block';
      // Recolor: lib emits white background rect + black path. Replace fills.
      svg.querySelectorAll('rect').forEach(r => { r.setAttribute('fill', bg); });
      svg.querySelectorAll('path').forEach(p => { p.setAttribute('fill', fg); });
    }
  } catch (err) {
    host.textContent = 'QR error: ' + (err && err.message || err);
    host.style.color = '#c00';
    host.style.whiteSpace = 'pre-wrap';
  }
}

// Process server-rendered qrcode elements (used by rail thumbs).
function renderQRCodesIn(root) {
  if (!root) return;
  const nodes = root.querySelectorAll('.el-qrcode');
  // Don't mark nodes wired before the library is here.
  if (!nodes.length || !needLib('qrcode')) return;
  nodes.forEach(node => {
    if (node.dataset.wired) return;
    node.dataset.wired = '1';
    const host = node.querySelector('.el-qrcode-render');
    if (!host) return;
    renderQRCodeInto(host, node.dataset.text || '', {
      ec: node.dataset.ec,
      bg: node.dataset.bg,
      fg: node.dataset.fg,
      margin: parseInt(node.dataset.margin || '4', 10),
    });
  });
}

// fillInput previews the field; typing happens in the viewer only.
function fillInput(node, el) {
  const c = el.content || {};
  const inp = document.createElement('input');
  inp.type = 'text';
  inp.readOnly = true;
  inp.value = c.value || '';
  inp.placeholder = c.placeholder || '';
  inp.style.cssText = 'width:100%;height:100%;box-sizing:border-box;padding:0 0.5em;border:1px solid currentColor;border-radius:6px;font-family:inherit;pointer-events:none;';
  inp.style.fontSize = themeFontSize(c.fontSize);
  inp.style.color = c.color || 'inherit';
  inp.style.background = c.background || 'transparent';
  node.appendChild(inp);
}

function fillQRCode(node, el) {
  const c = el.content || {};
  const bg = c.background || '#ffffff';
  node.style.background = bg;
  const host = document.createElement('div');
  host.className = 'el-qrcode-render';
  host.style.width = '100%';
  host.style.height = '100%';
  host.style.display = 'flex';
  host.style.alignItems = 'center';
  host.style.justifyContent = 'center';
  host.style.overflow = 'hidden';
  host.style.pointerEvents = 'none';
  node.appendChild(host);
  renderQRCodeInto(host, c.text || '', {
    ec: c.errorCorrection,
    bg,
    fg: c.foreground,
    margin: Number.isFinite(c.margin) ? c.margin : 1,
  });
}

// fillChart renders a chart element by stamping the content JSON onto the
// node's data-chart attribute and asking ui/chart.js to draw it. Live
// inspector edits call renderCanvas() which rebuilds the element node from
// scratch — so each edit gets a fresh SVG without manual diffing.
function fillChart(node, el) {
  const c = el.content || {};
  if (c.style && c.style.background) node.style.background = c.style.background;
  // Stash the JSON on the node so chart.js can read it from a single place.
  try {
    node.setAttribute('data-chart', JSON.stringify(c));
  } catch (e) {
    node.setAttribute('data-chart', '{}');
  }
  const host = document.createElement('div');
  host.className = 'el-chart-render';
  host.style.width = '100%';
  host.style.height = '100%';
  host.style.display = 'block';
  host.style.overflow = 'hidden';
  host.style.pointerEvents = 'none';
  node.appendChild(host);
  // Render after the node lands in the DOM with a real size. renderCanvas
  // appends the node, then DOM layout flushes synchronously when offsetWidth
  // is read inside chart.js, so calling immediately is enough.
  if (needLib('chart')) {
    queueMicrotask(() => {
      try { window.Slides.chart.renderChartNode(node, state.deck && state.deck.theme); }
      catch (e) { /* swallow — error already shown by chart.js */ }
    });
  }
}

function fillTerminal(node, el) {
  const c = el.content || {};
  const box = document.createElement('div');
  box.className = 'el-terminal-box';
  box.style.width = '100%';
  box.style.height = '100%';
  box.style.boxSizing = 'border-box';
  box.style.padding = '16px';
  box.style.background = c.background || '#1e1e1e';
  box.style.color = c.color || '#f0f0f0';
  box.style.fontFamily = terminalFontFamily(c.fontFamily) + ', "Noto Color Emoji"';
  box.style.fontSize = terminalFontSize(c.fontSize);
  box.style.overflow = 'auto';
  if (c.hideScrollbarX) box.classList.add('hide-scroll-x');
  if (c.hideScrollbarY) box.classList.add('hide-scroll-y');
  box.style.whiteSpace = 'pre-wrap';
  box.style.wordBreak = 'break-all';

  if (!c.hideCommand) {
    const prompt = document.createElement('div');
    prompt.style.opacity = '.85';
    prompt.textContent = (c.prompt || '$ ') + (c.command || '');
    box.appendChild(prompt);
  }

  const out = document.createElement('div');
  out.className = 'el-terminal-out';
  out.textContent = '(preview — Run from inspector or in viewer)';
  out.style.opacity = '.5';
  box.appendChild(out);

  node.appendChild(box);

  if (!(c.runButtonOnCode && c.commandFromCodeId)) drawRunButton(node, el, el);
}

// drawRunButton previews a terminal's Run button on host, the canvas node of
// hostEl: the terminal itself, or the code element that holds its command.
function drawRunButton(node, termEl, hostEl) {
  const c = termEl.content || {};
  if (c.hideRunButton) return;
  const el = hostEl;
  const runH = c.runButtonH || 'right';
  const btn = document.createElement('div');
  btn.textContent = state.deck?.theme?.runLabel || '▶ Run';
  // Offset the button by the element's padding so it sits inside the padded
  // content area (i.e. on top of the terminal box), not flush to the outer
  // .el edge. Absolute-position offsets are measured from the padding edge,
  // so we add the padding values back in explicitly.
  const pad = el.padding || {};
  const padTop   = pad.top   | 0;
  const padLeft  = pad.left  | 0;
  const padRight = pad.right | 0;
  const vCss = c.runButtonV === 'bottom' ? `bottom:${8 + (pad.bottom | 0)}px;` : `top:${8 + padTop}px;`;
  let posCss = '';
  if (runH === 'left')        posCss = `left:${8 + padLeft}px;`;
  else if (runH === 'center') posCss = 'left:50%;transform:translateX(-50%);';
  else                        posCss = `right:${8 + padRight}px;`;
  btn.style.cssText = `position:absolute;z-index:2;pointer-events:none;` + vCss + posCss +
    'background:#2a4a2a;border:1px solid #3a6a3a;color:#fff;padding:4px 10px;border-radius:3px;opacity:.85;';
  if (c.runFontFamily) btn.style.fontFamily = c.runFontFamily;
  if (c.runFontSize)   btn.style.fontSize   = c.runFontSize;
  // On a code element with a Copy button, share the top-right corner in one
  // row (Run left of Copy), as the viewer does.
  const copyBtn = (termEl !== hostEl && c.runButtonV !== 'bottom' && runH === 'right')
    ? node.querySelector(':scope > .el-code-copy, :scope > .el-btn-dock > .el-code-copy') : null;
  if (copyBtn) {
    btn.style.position = 'static';
    btn.style.top = btn.style.right = btn.style.bottom = btn.style.left = '';
    // A second terminal on the same code element joins the existing row.
    if (copyBtn.parentElement.classList.contains('el-btn-dock')) { copyBtn.before(btn); return; }
    const dock = document.createElement('div');
    dock.className = 'el-btn-dock';
    dock.style.cssText = 'position:absolute;top:8px;right:8px;z-index:2;display:flex;gap:6px;align-items:center;pointer-events:none;';
    copyBtn.style.position = 'static';
    dock.append(btn, copyBtn);
    node.appendChild(dock);
    return;
  }
  node.appendChild(btn);
}

function fillURL(node, el) {
  const c = el.content || {};
  const inner = document.createElement('a');
  inner.className = 'el-text-inner';
  inner.style.width = '100%';
  inner.style.wordWrap = 'break-word';
  inner.style.whiteSpace = 'pre-wrap';
  inner.style.textDecoration = 'underline';
  // Scheme allowlist mirrors render/render.go renderURL (javascript: etc. → '#').
  inner.href = Slides.md.safeLinkURL(c.url || '#');
  inner.target = '_blank';
  inner.onclick = e => {
    // Only open the link if we hold Ctrl/Cmd to avoid accidental navigation while editing
    if (!e.ctrlKey && !e.metaKey) {
      e.preventDefault();
    }
  };

  inner.style.fontSize = themeFontSize(c.fontSize);
  if (c.color) inner.style.color = c.color;
  if (c.fontFamily) inner.style.fontFamily = c.fontFamily;
  if (c.bold) inner.style.fontWeight = '700';
  if (c.italic) inner.style.fontStyle = 'italic';
  inner.innerHTML = inlineMd(c.text || 'Link');
  node.appendChild(inner);
}

// inlineMd / renderInlineJS now live in /static/markdown.js as
// Slides.md.render / Slides.md.renderInline (also exposed as globals for
// back-compat with editor call sites that reference them by bare name).

// ---------- Snap guides ----------

// Compute snap targets along each axis: canvas edges/center, and other elements'
// edges/centers. Returns nearest snap (within SNAP_DIST) for x and y separately,
// plus guide lines to draw.
// snapResize snaps the *moving edges* of an unrotated resize to the same
// targets snapPosition uses (canvas/container/peer edges and centers). Inputs
// are the proposed local-frame bbox `{nx, ny, nw, nh}` and `dir` from the
// handle (`l|r|t|b|tl|tr|bl|br`). Only the edges named in `dir` are eligible
// for snapping — the opposite edge stays anchored. Returns adjusted size + a
// `guides` array; if `lock` is true (aspect-ratio resize), no snap is applied,
// since a 1px snap on one axis would shift the other and cancel itself out.
//
// Caller is expected to skip this helper when the element is rotated; the
// math here assumes the dragged box is axis-aligned in canvas space.
function snapResize(el, dir, nx, ny, nw, nh) {
  const sl = state.currentSlide;
  const owner = findElementAndOwner(el.id);
  let xLines, yLines, peers;
  if (owner && owner.container) {
    const csz = visibleSize(owner.container);
    xLines = [0, csz.w / 2, csz.w];
    yLines = [0, csz.h / 2, csz.h];
    peers = owner.owner;
  } else if (owner && owner.cellRef) {
    const rect = cellRectInCanvas(owner.cellRef.tableID, owner.cellRef.row, owner.cellRef.col);
    const cw = rect ? rect.w : 0, ch = rect ? rect.h : 0;
    xLines = [0, cw / 2, cw];
    yLines = [0, ch / 2, ch];
    peers = owner.owner;
  } else {
    const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
    xLines = [0, cw / 2, cw];
    yLines = [0, ch / 2, ch];
    peers = sl.elements;
  }
  for (const o of peers) {
    if (o.id === el.id) continue;
    if (o.transform && (o.transform.rotate || 0) !== 0) continue;
    const op = visiblePos(o), os = visibleSize(o);
    xLines.push(op.x, op.x + os.w / 2, op.x + os.w);
    yLines.push(op.y, op.y + os.h / 2, op.y + os.h);
  }

  const guides = [];
  const parentOrigin = parentOriginInCanvas(owner);
  const offX = parentOrigin.x, offY = parentOrigin.y;

  // Snap whichever horizontal edge is moving. 'l' moves the left edge
  // (changes nx and nw); 'r' moves the right edge (changes only nw).
  if (dir.includes('l') || dir.includes('r')) {
    const movingEdgeX = dir.includes('l') ? nx : nx + nw;
    let bestLn = null, bestD = SNAP_DIST + 1;
    for (const ln of xLines) {
      const d = Math.abs(movingEdgeX - ln);
      if (d < bestD) { bestD = d; bestLn = ln; }
    }
    if (bestLn !== null && bestD <= SNAP_DIST) {
      const shift = bestLn - movingEdgeX;
      if (dir.includes('l')) {
        nx += shift;
        nw -= shift;
      } else {
        nw += shift;
      }
      guides.push({ axis: 'x', at: bestLn + offX });
    }
  }
  if (dir.includes('t') || dir.includes('b')) {
    const movingEdgeY = dir.includes('t') ? ny : ny + nh;
    let bestLn = null, bestD = SNAP_DIST + 1;
    for (const ln of yLines) {
      const d = Math.abs(movingEdgeY - ln);
      if (d < bestD) { bestD = d; bestLn = ln; }
    }
    if (bestLn !== null && bestD <= SNAP_DIST) {
      const shift = bestLn - movingEdgeY;
      if (dir.includes('t')) {
        ny += shift;
        nh -= shift;
      } else {
        nh += shift;
      }
      guides.push({ axis: 'y', at: bestLn + offY });
    }
  }
  return { x: nx, y: ny, w: Math.max(10, nw), h: Math.max(10, nh), guides };
}

// opts (optional): { w, h } override the moving box size (used by action
// ghosts whose future box differs from the element's base), and
// includeSelfRect adds the element's own base box as an alignment target (so a
// ghost's destination can snap to where the element starts). Element drags call
// it with no opts and behave exactly as before.
function snapPosition(el, nx, ny, opts) {
  opts = opts || {};
  const sl = state.currentSlide;
  const sz = visibleSize(el);
  const w = (typeof opts.w === 'number') ? opts.w : sz.w;
  const h = (typeof opts.h === 'number') ? opts.h : sz.h;

  // Snap targets depend on the dragged element's frame: a slide-root element
  // snaps to canvas edges and other root elements; a container child snaps to
  // the container's interior box and its sibling children. (Coordinates are
  // expressed in the dragged element's own frame, since `nx`/`ny` are in that
  // frame.)
  const owner = findElementAndOwner(el.id);
  let cw, ch, peers;
  if (owner && owner.container) {
    const csz = visibleSize(owner.container);
    cw = csz.w; ch = csz.h; peers = owner.owner;
  } else if (owner && owner.cellRef) {
    const rect = cellRectInCanvas(owner.cellRef.tableID, owner.cellRef.row, owner.cellRef.col);
    cw = rect ? rect.w : 0; ch = rect ? rect.h : 0; peers = owner.owner;
  } else {
    cw = state.deck.canvas.width; ch = state.deck.canvas.height; peers = sl.elements;
  }

  const xLines = [0, cw / 2, cw];
  const yLines = [0, ch / 2, ch];
  // Peer rectangles (local frame), used both for edge lines and spacing gaps.
  const rects = [];
  for (const o of peers) {
    const isSelf = o.id === el.id;
    if (isSelf && !opts.includeSelfRect) continue;
    if (o.transform && (o.transform.rotate || 0) !== 0) continue; // skip rotated for sanity
    const op = visiblePos(o), os = visibleSize(o);
    xLines.push(op.x, op.x + os.w / 2, op.x + os.w);
    yLines.push(op.y, op.y + os.h / 2, op.y + os.h);
    // Don't add the element to spacing-distribution rects (a box can't be
    // evenly spaced against itself); only its edges/center are alignment targets.
    if (!isSelf) rects.push({ left: op.x, top: op.y, right: op.x + os.w, bottom: op.y + os.h, w: os.w, h: os.h });
  }

  // Convert local-frame coords back to canvas-absolute for drawing.
  const parentOrigin = parentOriginInCanvas(owner);
  const offX = parentOrigin.x, offY = parentOrigin.y;

  // Pick the best candidate per axis. A candidate is { coord, dist, guides },
  // where `coord` is the proposed nx (axis 'x') or ny (axis 'y') and `dist` is
  // the distance from the un-snapped value. Edge/center alignment and
  // equal-spacing distribution compete on the same footing; the closest within
  // tolerance wins (the first one on a tie). This runs per mousemove and the
  // spacing search is O(n²), so only a candidate that beats the current best
  // is materialized: no per-candidate allocation.
  const boxX = { v: null }, boxY = { v: null };

  // --- edge / center alignment ---
  const cxs = [nx, nx + w / 2, nx + w];
  for (const cv of cxs) {
    for (const ln of xLines) {
      const d = Math.abs(ln - cv);
      if (snapBetter(boxX, d)) boxX.v = { coord: nx + (ln - cv), dist: d, guides: [{ axis: 'x', at: ln + offX }] };
    }
  }
  const cys = [ny, ny + h / 2, ny + h];
  for (const cv of cys) {
    for (const ln of yLines) {
      const d = Math.abs(ln - cv);
      if (snapBetter(boxY, d)) boxY.v = { coord: ny + (ln - cv), dist: d, guides: [{ axis: 'y', at: ln + offY }] };
    }
  }

  // --- equal-spacing distribution ---
  pushSpacingCandidates('x', boxX, nx, ny, w, h, rects, offX, offY);
  pushSpacingCandidates('y', boxY, nx, ny, w, h, rects, offX, offY);

  const bestX = boxX.v, bestY = boxY.v;

  const guides = [];
  if (bestX) { nx = bestX.coord; guides.push(...bestX.guides); }
  if (bestY) { ny = bestY.coord; guides.push(...bestY.guides); }
  return { x: Math.round(nx), y: Math.round(ny), guides };
}

// snapPoint snaps a single point (a line endpoint) to the same alignment
// targets element drags use — canvas/container edges & center and peer element
// edges & centers — within SNAP_DIST. The point is in the element's owner-local
// frame; returned guides are canvas-absolute (matching snapPosition/drawGuides).
function snapPoint(el, x, y) {
  const sl = state.currentSlide;
  if (!sl) return { x, y, guides: [] };
  const owner = findElementAndOwner(el.id);
  let cw, ch, peers;
  if (owner && owner.container) {
    const csz = visibleSize(owner.container);
    cw = csz.w; ch = csz.h; peers = owner.owner;
  } else if (owner && owner.cellRef) {
    const rect = cellRectInCanvas(owner.cellRef.tableID, owner.cellRef.row, owner.cellRef.col);
    cw = rect ? rect.w : 0; ch = rect ? rect.h : 0; peers = owner.owner;
  } else {
    cw = state.deck.canvas.width; ch = state.deck.canvas.height; peers = sl.elements;
  }
  const xLines = [0, cw / 2, cw];
  const yLines = [0, ch / 2, ch];
  for (const o of peers) {
    if (o.id === el.id) continue;
    if (o.transform && (o.transform.rotate || 0) !== 0) continue; // skip rotated for sanity
    const op = visiblePos(o), os = visibleSize(o);
    xLines.push(op.x, op.x + os.w / 2, op.x + os.w);
    yLines.push(op.y, op.y + os.h / 2, op.y + os.h);
  }
  const parentOrigin = parentOriginInCanvas(owner);
  const offX = parentOrigin.x, offY = parentOrigin.y;
  let bestX = null, bestY = null;
  for (const ln of xLines) { const d = Math.abs(ln - x); if (d <= SNAP_DIST && (!bestX || d < bestX.d)) bestX = { ln, d }; }
  for (const ln of yLines) { const d = Math.abs(ln - y); if (d <= SNAP_DIST && (!bestY || d < bestY.d)) bestY = { ln, d }; }
  const guides = [];
  if (bestX) { x = bestX.ln; guides.push({ axis: 'x', at: bestX.ln + offX }); }
  if (bestY) { y = bestY.ln; guides.push({ axis: 'y', at: bestY.ln + offY }); }
  return { x: Math.round(x), y: Math.round(y), guides };
}

// snapBetter: would a candidate at distance d replace the box's current best?
function snapBetter(box, d) {
  return d <= SNAP_DIST && (!box.v || d < box.v.dist);
}

// Offer equal-spacing snap candidates for one axis to `box` (see snapPosition). The dragged element snaps so
// that the gap it forms with a neighbour matches an existing gap between two
// peers that share the same row (axis 'x') or column (axis 'y') — i.e. peers
// whose perpendicular interval overlaps the dragged element's. Each candidate
// carries gap-measurement guides: the reference gap plus the newly-equal gap.
function pushSpacingCandidates(axis, box, nx, ny, w, h, rects, offX, offY) {
  const isX = axis === 'x';
  const dragNear = isX ? nx : ny;                 // leading edge along the axis
  const size = isX ? w : h;
  const perpA = isX ? ny : nx;                    // dragged perpendicular interval
  const perpB = isX ? ny + h : nx + w;

  // Peers sharing the band (perpendicular overlap with the dragged element).
  const band = rects.filter(r => {
    const a = isX ? r.top : r.left;
    const b = isX ? r.bottom : r.right;
    return a < perpB && perpA < b;
  }).map(r => ({
    near: isX ? r.left : r.top,
    far:  isX ? r.right : r.bottom,
    pa:   isX ? r.top : r.left,                   // perpendicular interval (for drawing)
    pb:   isX ? r.bottom : r.right,
  }));
  if (band.length < 2) return;                    // need a reference pair
  band.sort((p, q) => p.near - q.near);

  // Existing gaps between consecutive band peers.
  const gaps = [];
  for (let i = 0; i < band.length - 1; i++) {
    const g = band[i + 1].near - band[i].far;
    if (g > 0) gaps.push({ g, a: band[i], b: band[i + 1] });
  }

  // A gap-bar guide between axis coords `s`..`e` at perpendicular position `p`.
  const drawPerp = (isX ? ny + h / 2 : nx + w / 2);
  const mkGap = (s, e, p) => isX
    ? { type: 'gap', axis: 'x', y: p + offY, x1: s + offX, x2: e + offX }
    : { type: 'gap', axis: 'y', x: p + offX, y1: s + offY, y2: e + offY };
  const refPerpOf = (ref) => (Math.max(ref.a.pa, ref.b.pa) + Math.min(ref.a.pb, ref.b.pb)) / 2;

  // Match each existing gap by placing the dragged element just before/after a
  // band peer with the same gap.
  for (const ref of gaps) {
    const G = ref.g;
    for (const p of band) {
      const after = p.far + G;                    // dragged.near = after
      const dA = Math.abs(after - dragNear);
      if (snapBetter(box, dA)) box.v = { coord: after, dist: dA,
        guides: [mkGap(ref.a.far, ref.b.near, refPerpOf(ref)), mkGap(p.far, after, drawPerp)] };
      const before = p.near - G - size;           // dragged.far = p.near - G
      const dB = Math.abs(before - dragNear);
      if (snapBetter(box, dB)) box.v = { coord: before, dist: dB,
        guides: [mkGap(ref.a.far, ref.b.near, refPerpOf(ref)), mkGap(before + size, p.near, drawPerp)] };
    }
  }

  // Centered between a consecutive pair: equal gap on both sides.
  for (let i = 0; i < band.length - 1; i++) {
    const a = band[i], b = band[i + 1];
    const free = b.near - a.far;
    if (free <= size) continue;
    const gap = (free - size) / 2;
    const coord = a.far + gap;
    const d = Math.abs(coord - dragNear);
    if (!snapBetter(box, d)) continue;
    const p = (Math.max(a.pa, b.pa) + Math.min(a.pb, b.pb)) / 2;
    box.v = { coord, dist: d, guides: [mkGap(a.far, coord, p), mkGap(coord + size, b.near, p)] };
  }
}

function drawGuides(guides) {
  const layer = document.getElementById('guide-layer');
  if (!layer) return;
  layer.innerHTML = '';
  const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
  for (const g of guides) {
    if (g.type === 'gap') { drawGapGuide(layer, g); continue; }
    const ln = document.createElement('div');
    ln.style.position = 'absolute';
    ln.style.background = '#ff3366';
    if (g.axis === 'x') {
      ln.style.left = g.at + 'px';
      ln.style.top = '0';
      ln.style.width = '1px';
      ln.style.height = ch + 'px';
    } else {
      ln.style.top = g.at + 'px';
      ln.style.left = '0';
      ln.style.height = '1px';
      ln.style.width = cw + 'px';
    }
    layer.appendChild(ln);
  }
}

// A gap-measurement guide: a thin bar spanning the gap with end caps and a px
// label, used to show equal spacing during distribution snapping.
function drawGapGuide(layer, g) {
  const PINK = '#ff3366', CAP = 7;
  const seg = (left, top, width, height) => {
    const d = document.createElement('div');
    d.style.position = 'absolute';
    d.style.background = PINK;
    d.style.left = left + 'px';
    d.style.top = top + 'px';
    d.style.width = width + 'px';
    d.style.height = height + 'px';
    layer.appendChild(d);
  };
  if (g.axis === 'x') {
    const x1 = Math.min(g.x1, g.x2), x2 = Math.max(g.x1, g.x2);
    seg(x1, g.y, x2 - x1, 1);
    seg(x1, g.y - CAP, 1, CAP * 2);
    seg(x2, g.y - CAP, 1, CAP * 2);
    addGapLabel(layer, (x1 + x2) / 2, g.y, Math.round(x2 - x1));
  } else {
    const y1 = Math.min(g.y1, g.y2), y2 = Math.max(g.y1, g.y2);
    seg(g.x, y1, 1, y2 - y1);
    seg(g.x - CAP, y1, CAP * 2, 1);
    seg(g.x - CAP, y2, CAP * 2, 1);
    addGapLabel(layer, g.x, (y1 + y2) / 2, Math.round(y2 - y1));
  }
}

function addGapLabel(layer, cx, cy, px) {
  const t = document.createElement('div');
  t.textContent = px + 'px';
  t.style.position = 'absolute';
  t.style.left = cx + 'px';
  t.style.top = cy + 'px';
  t.style.transform = 'translate(-50%, -160%)';
  t.style.background = '#ff3366';
  t.style.color = '#fff';
  t.style.font = '600 16px system-ui, sans-serif';
  t.style.lineHeight = '1';
  t.style.padding = '2px 5px';
  t.style.borderRadius = '4px';
  t.style.whiteSpace = 'nowrap';
  layer.appendChild(t);
}

// ---------- Selection / drag / resize / rotate ----------

// Geometry accessors that follow init overrides. When a slide action with
// trigger="init" sets position or size for this element, the visible
// (rendered) geometry comes from that init — drag/resize handles, snap
// targets, and ghost previews must follow it so "what you see is what you edit."
//
// Multiple init entries targeting the same element: the *last* one wins
// (later inits override earlier in declaration order), so we walk from the end.
function slideInitsForTarget(elID) {
  const sl = state.currentSlide;
  if (!sl || !Array.isArray(sl.actions)) return [];
  return sl.actions.filter(a => a.trigger === 'init' && a.target === elID && a.to);
}
function visiblePos(el) {
  const inits = slideInitsForTarget(el.id);
  for (let i = inits.length - 1; i >= 0; i--) {
    if (inits[i].to.position) return inits[i].to.position;
  }
  return el.position;
}
function visibleSize(el) {
  const inits = slideInitsForTarget(el.id);
  for (let i = inits.length - 1; i >= 0; i--) {
    if (inits[i].to.size) return inits[i].to.size;
  }
  return el.size;
}
// Mutate the visible position. If an init action sets position for this
// element, write into that init's `to.position` (so the rendered state
// moves with the user's drag); otherwise fall back to the element's base.
function writeVisiblePos(el, x, y) {
  const inits = slideInitsForTarget(el.id);
  for (let i = inits.length - 1; i >= 0; i--) {
    if (inits[i].to.position) {
      inits[i].to.position.x = x;
      inits[i].to.position.y = y;
      return;
    }
  }
  el.position.x = x;
  el.position.y = y;
}
function writeVisibleSize(el, w, h) {
  const inits = slideInitsForTarget(el.id);
  for (let i = inits.length - 1; i >= 0; i--) {
    if (inits[i].to.size) {
      inits[i].to.size.w = w;
      inits[i].to.size.h = h;
      return;
    }
  }
  el.size.w = w;
  el.size.h = h;
}

function buildHandles(el, offset) {
  // Lines get two endpoint handles instead of the 8 box handles + rotate.
  if (isLine(el)) return buildLineHandles(el, offset);
  const wrap = document.createElement('div');
  // At a timeline moment the handles sit where the element is then.
  const mg = window.Timeline ? Timeline.momentGeom(el) : null;
  const p = mg ? { x: mg.x, y: mg.y } : visiblePos(el);
  const sz = mg ? { w: mg.w, h: mg.h } : visibleSize(el);
  const ox = offset ? offset.x : 0;
  const oy = offset ? offset.y : 0;
  wrap.style.position = 'absolute';
  wrap.style.left = (p.x + ox) + 'px';
  wrap.style.top = (p.y + oy) + 'px';
  wrap.style.width = sz.w + 'px';
  wrap.style.height = sz.h + 'px';
  wrap.style.pointerEvents = 'none';
  wrap.style.zIndex = 9998;
  const sx = el.transform.scale.x || 1;
  const sy = el.transform.scale.y || 1;
  wrap.style.transform = `rotate(${mg ? mg.rot : (el.transform.rotate || 0)}deg) scale(${sx},${sy})`;
  wrap.style.transformOrigin = 'center center';

  const positions = [
    { name: 'tl', x: 0,   y: 0   }, { name: 't',  x: 0.5, y: 0   }, { name: 'tr', x: 1, y: 0 },
    { name: 'l',  x: 0,   y: 0.5 },                                  { name: 'r',  x: 1, y: 0.5 },
    { name: 'bl', x: 0,   y: 1   }, { name: 'b',  x: 0.5, y: 1   }, { name: 'br', x: 1, y: 1 },
  ];
  for (const p of positions) {
    const h = document.createElement('div');
    h.className = 'handle ' + p.name;
    h.style.left = `calc(${p.x * 100}% - 6px)`;
    h.style.top  = `calc(${p.y * 100}% - 6px)`;
    h.addEventListener('mousedown', e => startResize(e, el, p.name));
    wrap.appendChild(h);
  }
  // rotate handle above top
  const r = document.createElement('div');
  r.className = 'handle rot';
  r.style.left = `calc(50% - 6px)`;
  r.style.top  = `-32px`;
  r.addEventListener('mousedown', e => startRotate(e, el));
  wrap.appendChild(r);
  return wrap;
}

// buildLineHandles places one handle at each endpoint of a line. The wrapper is
// not rotated/scaled (lines have identity transform); handles sit at absolute
// canvas coords. A bound endpoint gets a distinct class for visual feedback.
function buildLineHandles(el, offset) {
  const wrap = document.createElement('div');
  wrap.style.position = 'absolute';
  wrap.style.left = '0';
  wrap.style.top = '0';
  wrap.style.pointerEvents = 'none';
  wrap.style.zIndex = 9998;
  const ox = offset ? offset.x : 0;
  const oy = offset ? offset.y : 0;
  const c = el.content;
  for (const which of ['from', 'to']) {
    const pt = c[which];
    if (!pt) continue;
    const h = document.createElement('div');
    h.className = 'handle line-end' + (pt.bind ? ' bound' : '');
    h.style.left = (pt.x + ox - 6) + 'px';
    h.style.top  = (pt.y + oy - 6) + 'px';
    h.addEventListener('mousedown', e => startLineEndpointDrag(e, el, which));
    wrap.appendChild(h);
  }
  return wrap;
}

// startLineEndpointDrag drags one endpoint of a line. The endpoint snaps to the
// nearest anchor point of a sibling element within LINE_SNAP_DIST and binds to
// it; otherwise the bind is cleared and the point follows the cursor.
const LINE_SNAP_DIST = 12;
function startLineEndpointDrag(ev, el, which) {
  ev.stopPropagation();
  ev.preventDefault();
  pushHistory();
  const scaler = $('canvas-scaler');
  const pt = el.content[which];
  // Siblings in the same owner are candidate bind targets (exclude self).
  // Endpoints are in owner-local coords, so convert the canvas-space mouse
  // position by the owner's origin (0,0 for slide-root, parent box for nested).
  const r0 = findElementAndOwner(el.id);
  const origin = r0 ? parentOriginInCanvas(r0) : { x: 0, y: 0 };
  const siblings = (r0 ? r0.owner : (state.currentSlide ? state.currentSlide.elements : []))
    .filter(s => s.id !== el.id && !isLine(s));
  // Measured once: the canvas doesn't move during the drag, and reading the
  // rect per mousemove forces a layout right after the previous frame's rebuild.
  const rect = scaler.getBoundingClientRect();

  function move(e) {
    let x = (e.clientX - rect.left) / state.scale - origin.x;
    let y = (e.clientY - rect.top)  / state.scale - origin.y;
    let bind = null;
    let guides = [];
    if (!e.altKey) {
      // 1. Bind to the nearest shape anchor point (takes precedence).
      let best = LINE_SNAP_DIST;
      for (const s of siblings) {
        const anchors = elementAnchorPoints(s);
        for (const name in anchors) {
          const a = anchors[name];
          const d = Math.hypot(a.x - x, a.y - y);
          if (d < best) { best = d; x = a.x; y = a.y; bind = { elementId: s.id, anchor: name }; }
        }
      }
      // 2. Otherwise snap to the same alignment guides element drags use
      //    (canvas/container edges & center, peer element edges & centers).
      if (!bind) {
        const sn = snapPoint(el, x, y);
        x = sn.x; y = sn.y; guides = sn.guides;
      }
    }
    pt.x = Math.round(x);
    pt.y = Math.round(y);
    if (bind) pt.bind = bind; else delete pt.bind;
    recomputeLineBox(el);
    renderCanvasRAF(true, () => {
      drawGuides(guides);
      syncInspectorGeom(el);
    });
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    drawGuides([]);
    commitDirty();
    renderInspector();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

// ─── Action ghosts (A4) ──────────────────────────────────────────────────
//
// For each property-delta action on the selected element, render a
// translucent box at the action's target state. The user can drag the box
// to update action.to.position; corner handles update action.to.size; a
// rotate handle updates action.to.transform.rotate.

// Apply a single ActionTo block to `out` in place. Mirrors the field-by-field
// logic of model.applyTo on the server side. Used by collapseSlideToEndState
// and applySlideInitsJS.
function applyToBlock(out, to) {
  if (!to) return;
  if (to.position) {
    if (typeof to.position.x === 'number') out.position.x = to.position.x;
    if (typeof to.position.y === 'number') out.position.y = to.position.y;
  }
  if (to.size) {
    if (typeof to.size.w === 'number') out.size.w = to.size.w;
    if (typeof to.size.h === 'number') out.size.h = to.size.h;
  }
  if (to.transform) {
    out.transform = out.transform || { scale: { x: 1, y: 1 }, rotate: 0, skew: { x: 0, y: 0 } };
    // Zero on Scale/Skew is treated as "inherit" — same convention as
    // model.applyTo on the server and applyTo in viewer.html. See the
    // ActionTransform doc comment for why pre-fix decks have explicit
    // {x:0,y:0} baked into rotate-only actions.
    if (to.transform.scale) {
      if (typeof to.transform.scale.x === 'number' && to.transform.scale.x !== 0) out.transform.scale.x = to.transform.scale.x;
      if (typeof to.transform.scale.y === 'number' && to.transform.scale.y !== 0) out.transform.scale.y = to.transform.scale.y;
    }
    if (typeof to.transform.rotate === 'number') out.transform.rotate = to.transform.rotate;
    if (to.transform.skew) {
      if (typeof to.transform.skew.x === 'number' && to.transform.skew.x !== 0) out.transform.skew.x = to.transform.skew.x;
      if (typeof to.transform.skew.y === 'number' && to.transform.skew.y !== 0) out.transform.skew.y = to.transform.skew.y;
    }
  }
  if (typeof to.opacity === 'number') out.opacity = to.opacity;
  if (to.color)      { out.content = out.content || {}; out.content.color = to.color; }
  if (to.background) {
    out.content = out.content || {};
    if (out.type === 'shape') out.content.fill = to.background;
    else                      out.content.background = to.background;
  }
}

// Return a single element's view with init-trigger slide actions applied to
// its base state. Looks up sl.actions for entries with this element as
// target and trigger=="init"; mirrors model.ApplySlideInits on the server.
// Used by the canvas renderer (per-element call site) so elements draw at
// their post-init resting state.
function applyInitsToElementView(sl, el) {
  if (!sl || !Array.isArray(sl.actions) || !sl.actions.length) return el;
  let cloned = false;
  let out = el;
  for (const a of sl.actions) {
    if (a.trigger !== 'init' || !a.to || a.target !== el.id) continue;
    if (!cloned) { out = JSON.parse(JSON.stringify(el)); cloned = true; }
    applyToBlock(out, a.to);
  }
  return out;
}

// Return a single element's view with EVERY slide action that targets it
// applied in declaration order, so the result represents the
// post-animation state. Mirrors model.CollapseSlideForPrint per-element.
// Used by the editor's "End state" toggle.
function collapseElementEndState(sl, el) {
  if (!sl || !Array.isArray(sl.actions) || !sl.actions.length) return el;
  // Clone lazily: most elements have no actions, and this runs per element
  // on every canvas rebuild (per rAF during gestures, per keystroke).
  let out = el;
  for (const a of sl.actions) {
    if (a.target !== el.id) continue;
    if (out === el) out = JSON.parse(JSON.stringify(el));
    if (a.to) {
      applyToBlock(out, a.to);
      continue;
    }
    if (a.type === 'fade-in' || a.type === 'fly-in' || a.type === 'zoom-in' || a.type === 'wipe') {
      out.opacity = 1;
    } else if (a.type === 'fade-out') {
      out.opacity = 0;
    }
  }
  return out;
}

// Does any slide action target this element? Used to decide whether selection
// handles are safe to draw in end-state view: with no actions, an element's
// end-state equals its authored state, so dragging a handle edits the base
// geometry unambiguously. With actions, end-state is a collapsed snapshot and
// handles would be ambiguous, so we keep suppressing them there.
function elementHasActions(sl, elID) {
  if (!sl || !Array.isArray(sl.actions)) return false;
  return sl.actions.some(a => a.target === elID);
}

// Show selection handles in authored view always, and in end-state view only
// when the element has no actions (end-state == base, so resizing is safe).
function handlesAllowedFor(elID) {
  if (!state.showEndState) return true;
  return !elementHasActions(state.currentSlide, elID);
}

function buildActionGhosts(el) {
  const sl = state.currentSlide;
  if (!sl || !Array.isArray(sl.actions)) return [];
  // Only ghost actions that target THIS element. Walk in slide-action order
  // so non-init entries chain off the post-init base.
  const bp = visiblePos(el), bs = visibleSize(el);
  let cur = {
    x: bp.x, y: bp.y,
    w: bs.w, h: bs.h,
    rot: el.transform?.rotate || 0,
    op: typeof el.opacity === 'number' ? el.opacity : 1,
  };
  const ghosts = [];
  let stepIdx = 0;
  for (let i = 0; i < sl.actions.length; i++) {
    const a = sl.actions[i];
    if (a.target !== el.id) continue;
    if (a.trigger === 'init') continue; // already folded into visiblePos/visibleSize
    if (a.trigger === 'click') stepIdx++;
    if (!a.to) continue;
    const next = { ...cur };
    if (a.to.position) {
      if (typeof a.to.position.x === 'number') next.x = a.to.position.x;
      if (typeof a.to.position.y === 'number') next.y = a.to.position.y;
    }
    if (a.to.size) {
      if (typeof a.to.size.w === 'number') next.w = a.to.size.w;
      if (typeof a.to.size.h === 'number') next.h = a.to.size.h;
    }
    if (a.to.transform && typeof a.to.transform.rotate === 'number') {
      next.rot = a.to.transform.rotate;
    }
    if (typeof a.to.opacity === 'number') next.op = a.to.opacity;

    // The ghost passes the slide-level action index (i) so drag/resize/rotate
    // edits the right entry directly in sl.actions.
    const g = buildGhostNode(el, i, a, cur, next, stepIdx);
    // move-start's destination is fixed (the start position): show, don't edit.
    if (a.type === 'move-start') { g.style.pointerEvents = 'none'; g.style.cursor = 'default'; }
    ghosts.push(g);
    ghosts.push(buildConnector(cur, next));
    cur = next;
  }
  return ghosts;
}

function buildGhostNode(el, actionIdx, action, prev, next, stepIdx) {
  const wrap = document.createElement('div');
  wrap.className = 'action-ghost';
  wrap.dataset.actI = actionIdx;
  wrap.style.cssText =
    `position:absolute;left:${next.x}px;top:${next.y}px;` +
    `width:${next.w}px;height:${next.h}px;` +
    `transform:rotate(${next.rot}deg);transform-origin:center center;` +
    `border:2px dashed #ff8c00;background:rgba(255,140,0,0.08);` +
    `box-sizing:border-box;z-index:8500;cursor:move;`;
  // Badge.
  const badge = document.createElement('div');
  badge.textContent = stepIdx > 0 ? String(stepIdx) : '·';
  badge.style.cssText =
    `position:absolute;left:-2px;top:-22px;` +
    `min-width:24px;height:20px;padding:0 6px;` +
    `display:flex;align-items:center;justify-content:center;` +
    `background:#ff8c00;color:#fff;font-weight:700;font-size:12px;` +
    `border-radius:10px;pointer-events:none;`;
  wrap.appendChild(badge);

  // Drag the ghost body to set to.position.
  wrap.addEventListener('mousedown', e => startGhostDrag(e, el, actionIdx, action));

  // Resize handles: 4 corners. Only show for actions that animate size
  // OR that animate position (we can extend a move-action into a move+resize
  // by dragging a corner — auto-promotes).
  const corners = [
    { name: 'tl', x: 0,   y: 0   },
    { name: 'tr', x: 1,   y: 0   },
    { name: 'bl', x: 0,   y: 1   },
    { name: 'br', x: 1,   y: 1   },
  ];
  for (const c of corners) {
    const h = document.createElement('div');
    h.style.cssText =
      `position:absolute;left:calc(${c.x * 100}% - 5px);top:calc(${c.y * 100}% - 5px);` +
      `width:10px;height:10px;background:#ff8c00;border:1px solid #fff;` +
      `cursor:nwse-resize;z-index:1;`;
    h.addEventListener('mousedown', e => startGhostResize(e, el, actionIdx, action, c.name));
    wrap.appendChild(h);
  }
  // Rotate handle.
  const rh = document.createElement('div');
  rh.style.cssText =
    `position:absolute;left:calc(50% - 5px);top:-30px;` +
    `width:10px;height:10px;background:#ff8c00;border-radius:50%;` +
    `border:1px solid #fff;cursor:grab;z-index:1;`;
  rh.addEventListener('mousedown', e => startGhostRotate(e, el, actionIdx, action));
  wrap.appendChild(rh);
  return wrap;
}

function buildConnector(prev, next) {
  // Draw a line from the center of prev to the center of next.
  const x1 = prev.x + prev.w / 2;
  const y1 = prev.y + prev.h / 2;
  const x2 = next.x + next.w / 2;
  const y2 = next.y + next.h / 2;
  const dx = x2 - x1, dy = y2 - y1;
  const len = Math.hypot(dx, dy);
  if (len < 1) {
    const empty = document.createElement('div');
    return empty;
  }
  const angle = Math.atan2(dy, dx) * 180 / Math.PI;
  const ln = document.createElement('div');
  ln.className = 'action-connector';
  ln.style.cssText =
    `position:absolute;left:${x1}px;top:${y1}px;` +
    `width:${len}px;height:0;border-top:2px dashed #ff8c00;` +
    `transform-origin:0 0;transform:rotate(${angle}deg);` +
    `pointer-events:none;z-index:8400;opacity:0.7;`;
  return ln;
}

function startGhostDrag(ev, el, actionIdx, action) {
  // Ignore drags that started on a child handle.
  if (ev.target !== ev.currentTarget) return;
  ev.preventDefault();
  ev.stopPropagation();
  pushHistory();
  const startX = ev.clientX, startY = ev.clientY;
  const sl = state.currentSlide;
  const a = sl && sl.actions ? sl.actions[actionIdx] : null;
  if (!a) return;
  a.to = a.to || {};
  if (!a.to.position) {
    const vp = visiblePos(el);
    a.to.position = { x: vp.x, y: vp.y };
  }
  const ox = a.to.position.x, oy = a.to.position.y;
  // The ghost's box size at this action point — snap edges/centers honor it.
  const vs0 = visibleSize(el);
  const gw = a.to.size?.w ?? vs0.w;
  const gh = a.to.size?.h ?? vs0.h;

  function move(e) {
    const dx = (e.clientX - startX) / state.scale;
    const dy = (e.clientY - startY) / state.scale;
    let nx = Math.round(ox + dx);
    let ny = Math.round(oy + dy);
    // Snap the destination to canvas/peer edges & centers — and to the
    // element's own start box — exactly like a real element drag. Alt bypasses.
    let guides = [];
    if (!e.altKey) {
      const sn = snapPosition(el, nx, ny, { w: gw, h: gh, includeSelfRect: true });
      nx = sn.x; ny = sn.y; guides = sn.guides;
    }
    a.to.position.x = nx;
    a.to.position.y = ny;
    markDirty();
    // The actions panel's numbers catch up on mouseup: a full inspector
    // rebuild per frame re-wires dozens of handlers.
    renderCanvasRAF(true, () => drawGuides(guides));
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    drawGuides([]);
    commitDirty();
    renderInspector();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

function startGhostResize(ev, el, actionIdx, action, corner) {
  ev.preventDefault();
  ev.stopPropagation();
  pushHistory();
  const startX = ev.clientX, startY = ev.clientY;
  const sl = state.currentSlide;
  const a = sl && sl.actions ? sl.actions[actionIdx] : null;
  if (!a) return;
  a.to = a.to || {};
  // The ghost's current state at this action point. Fall back to the
  // visible (init-aware) base when the action doesn't override.
  const vp = visiblePos(el), vs = visibleSize(el);
  const baseW = a.to.size?.w ?? vs.w;
  const baseH = a.to.size?.h ?? vs.h;
  const baseX = a.to.position?.x ?? vp.x;
  const baseY = a.to.position?.y ?? vp.y;

  function move(e) {
    const dx = (e.clientX - startX) / state.scale;
    const dy = (e.clientY - startY) / state.scale;
    let nx = baseX, ny = baseY, nw = baseW, nh = baseH;
    if (corner === 'br') { nw = baseW + dx; nh = baseH + dy; }
    if (corner === 'tr') { nw = baseW + dx; nh = baseH - dy; ny = baseY + dy; }
    if (corner === 'bl') { nw = baseW - dx; nh = baseH + dy; nx = baseX + dx; }
    if (corner === 'tl') { nw = baseW - dx; nh = baseH - dy; nx = baseX + dx; ny = baseY + dy; }

    // Aspect-ratio lock for the future-state box. Defaults to the target
    // element's own lockRatio so a locked element stays locked while you set
    // its end size; the per-action checkbox (a.lockRatio) overrides that, and
    // holding Shift inverts the effective setting on the fly.
    let lock = (a.lockRatio === true || a.lockRatio === false) ? a.lockRatio : !!el.lockRatio;
    if (e.shiftKey) lock = !lock;
    if (lock && baseW > 0 && baseH > 0) {
      const ratio = baseW / baseH;
      // Drive off the axis the pointer moved most, like the element resize.
      if (Math.abs(dx / baseW) > Math.abs(dy / baseH)) nh = nw / ratio;
      else nw = nh * ratio;
      // Re-anchor the corner opposite the one being dragged so it stays put.
      if (corner === 'br') { nx = baseX; ny = baseY; }
      if (corner === 'tr') { nx = baseX; ny = baseY + baseH - nh; }
      if (corner === 'bl') { ny = baseY; nx = baseX + baseW - nw; }
      if (corner === 'tl') { nx = baseX + baseW - nw; ny = baseY + baseH - nh; }
    }
    if (nw < 10) nw = 10;
    if (nh < 10) nh = 10;

    // Snap moving edges to canvas/peer edges & centers (skipped while ratio is
    // locked — a 1px snap on one axis would desync the other — and on Alt).
    let guides = [];
    if (!lock && !e.altKey) {
      const sn = snapResize(el, corner, Math.round(nx), Math.round(ny), Math.round(nw), Math.round(nh));
      nx = sn.x; ny = sn.y; nw = sn.w; nh = sn.h; guides = sn.guides;
    }

    a.to.size = { w: Math.round(nw), h: Math.round(nh) };
    if (corner === 'tl' || corner === 'bl' || corner === 'tr') {
      a.to.position = { x: Math.round(nx), y: Math.round(ny) };
    }
    markDirty();
    // The actions panel's numbers catch up on mouseup: a full inspector
    // rebuild per frame re-wires dozens of handlers.
    renderCanvasRAF(true, () => drawGuides(guides));
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    drawGuides([]);
    commitDirty();
    renderInspector();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

function startGhostRotate(ev, el, actionIdx, action) {
  ev.preventDefault();
  ev.stopPropagation();
  pushHistory();
  const sl = state.currentSlide;
  const a = sl && sl.actions ? sl.actions[actionIdx] : null;
  if (!a) return;
  a.to = a.to || {};
  a.to.transform = a.to.transform || {};
  // Rotate around the ghost's center.
  const vp = visiblePos(el), vs = visibleSize(el);
  const cx = (a.to.position?.x ?? vp.x) + (a.to.size?.w ?? vs.w) / 2;
  const cy = (a.to.position?.y ?? vp.y) + (a.to.size?.h ?? vs.h) / 2;
  const r = $('canvas-scaler').getBoundingClientRect();
  const startAngle = Math.atan2(
    (ev.clientY - r.top)  / state.scale - cy,
    (ev.clientX - r.left) / state.scale - cx) * 180 / Math.PI;
  const baseRot = a.to.transform.rotate || 0;

  function move(e) {
    const ang = Math.atan2(
      (e.clientY - r.top)  / state.scale - cy,
      (e.clientX - r.left) / state.scale - cx) * 180 / Math.PI;
    let next = Math.round(baseRot + (ang - startAngle));
    if (e.shiftKey) next = Math.round(next / 15) * 15;
    a.to.transform.rotate = next;
    markDirty();
    renderCanvasRAF(true);
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    commitDirty();
    renderInspector();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

function startMarquee(ev) {
  if (!state.currentSlide) return;
  const additive = ev.shiftKey || ev.metaKey || ev.ctrlKey;
  const before = additive ? new Set(state.selectedIDs) : new Set();
  const scaler = $('canvas-scaler');
  const r = scaler.getBoundingClientRect();
  const startX = (ev.clientX - r.left) / state.scale;
  const startY = (ev.clientY - r.top)  / state.scale;
  let moved = false;
  const box = document.createElement('div');
  box.className = 'marquee';
  scaler.appendChild(box);

  function move(e) {
    moved = true;
    const cx = (e.clientX - r.left) / state.scale;
    const cy = (e.clientY - r.top)  / state.scale;
    const x = Math.min(startX, cx), y = Math.min(startY, cy);
    const w = Math.abs(cx - startX), h = Math.abs(cy - startY);
    box.style.left = x + 'px';
    box.style.top = y + 'px';
    box.style.width = w + 'px';
    box.style.height = h + 'px';
    const inside = state.currentSlide.elements.filter(el => {
      const ep = visiblePos(el), es = visibleSize(el);
      return ep.x < x + w && ep.x + es.w > x &&
             ep.y < y + h && ep.y + es.h > y;
    });
    // Marquee respects groups: any group touched by the rectangle gets pulled in whole.
    state.selectedIDs = expandGroups(new Set([...before, ...inside.map(el => el.id)]));
    state.selectedElID = inside.length ? inside[inside.length - 1].id : (state.selectedElID && state.selectedIDs.has(state.selectedElID) ? state.selectedElID : null);
    renderCanvasMarqueePreview();
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    if (!moved) selectOnly(null);
    box.remove();
    renderCanvas();
    renderInspector();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

// Lightweight re-tag without re-rendering the full DOM.
function renderCanvasMarqueePreview() {
  document.querySelectorAll('.canvas-scaler .el').forEach(node => {
    const id = node.dataset.id;
    node.classList.toggle('selected', state.selectedIDs.has(id));
    node.classList.toggle('primary', id === state.selectedElID && state.selectedIDs.size > 1);
  });
}

// groupPeers: every element id sharing this element's groupId (incl. itself).
// Returns just [id] when the element isn't in a group.
function groupPeers(id) {
  const sl = state.currentSlide;
  if (!sl) return [id];
  const target = sl.elements.find(e => e.id === id);
  if (!target || !target.groupId) return [id];
  return sl.elements.filter(e => e.groupId === target.groupId).map(e => e.id);
}

// expandGroups: given a set of selected ids, return the union with every peer
// of every group those ids touch.
function expandGroups(ids) {
  const sl = state.currentSlide;
  if (!sl) return new Set(ids);
  const groupsSeen = new Set();
  const out = new Set(ids);
  for (const id of ids) {
    const el = sl.elements.find(e => e.id === id);
    if (el && el.groupId) groupsSeen.add(el.groupId);
  }
  if (!groupsSeen.size) return out;
  for (const e of sl.elements) {
    if (e.groupId && groupsSeen.has(e.groupId)) out.add(e.id);
  }
  return out;
}

function selectOnly(id, opts) {
  state.selectedElID = id;
  if (!id) { state.selectedIDs = new Set(); markPresenceDirty(); return; }
  const ids = (opts && opts.skipGroup) ? [id] : groupPeers(id);
  state.selectedIDs = new Set(ids);
  markPresenceDirty();
}
function selectToggle(id, opts) {
  // Toggle the whole group as a unit unless skipGroup.
  const peers = (opts && opts.skipGroup) ? [id] : groupPeers(id);
  const allIn = peers.every(p => state.selectedIDs.has(p));
  if (allIn) {
    for (const p of peers) state.selectedIDs.delete(p);
    if (!state.selectedIDs.has(state.selectedElID)) {
      state.selectedElID = state.selectedIDs.size ? [...state.selectedIDs][0] : null;
    }
  } else {
    for (const p of peers) state.selectedIDs.add(p);
    state.selectedElID = id;
  }
  markPresenceDirty();
}

function exitActiveContainer() {
  if (!state.activeContainerID) return;
  state.activeContainerID = null;
  state.selectedElID = null;
  state.selectedIDs = new Set();
  renderCanvas();
  renderInspector();
}

// Manual double-click tracking. We can't rely on the DOM 'dblclick' event for
// containers because the first mousedown causes a re-render that destroys the
// node, and the browser only fires dblclick if both clicks land on the same
// surviving element. Track last (id, time, wasSelected) and if a second
// mousedown on the same id arrives within DBLCLICK_MS, treat it as a
// double-click. wasSelected captures the selection state *before* the prior
// click so we can require "select-first then dblclick" for tables.
const DBLCLICK_MS = 350;
let lastClick = { id: null, t: 0, wasSelected: false };

function onElementMouseDown(ev, el) {
  if (ev.target.closest('.handle')) return;
  if (ev.target.classList.contains('editing-text')) return;
  // While an element is being inline-edited (text/code/mermaid), ignore mouse
  // interactions anywhere inside it — clicking padding/scrollbars must not start
  // a drag or change selection. A click truly outside fires on another node and
  // blurs the editor, which commits the edit. Tables don't get the 'editing'
  // class (cell edits are guarded by 'editing-text' above), so this is a no-op
  // for them.
  if (ev.currentTarget.classList.contains('editing')) return;
  ev.stopPropagation();

  // Snapshot the selection state *before* this click handles selection,
  // so the manual dblclick detector can distinguish "select-first then
  // dblclick" (table cell edit) from a freshly placed table getting two
  // accidental clicks.
  const wasSelectedBefore = state.selectedElID === el.id;

  // Container double-click detection (manual — see comment on lastClick).
  // Only triggers when the same container is clicked twice in a row, not
  // already entered, and the second click lands on the container's own body.
  //
  // Use ev.timeStamp (when the click actually happened), NOT Date.now() (when
  // this handler runs). Selecting an element re-renders the whole canvas; for
  // heavy elements like mermaid the diagram re-renders asynchronously and keeps
  // the main thread busy, so the second click's handler can run >350ms after the
  // first even when the user double-clicked quickly. Date.now() measured here
  // would then exceed DBLCLICK_MS and the double-click would be missed; the
  // event timestamp reflects the real inter-click interval regardless of lag.
  const now = ev.timeStamp;
  if (
    el.type === 'container' &&
    state.activeContainerID !== el.id &&
    lastClick.id === el.id &&
    now - lastClick.t < DBLCLICK_MS
  ) {
    lastClick = { id: null, t: 0, wasSelected: false };
    onContainerDoubleClick(ev, el);
    return;
  }
  // Table cell activation: same manual double-click trick. The table must
  // have already been the primary selection at the time of the *previous*
  // click (select-first-then-edit), and this click must land on a cell.
  // - Markdown cell → activate cell editor (per-cell inspector).
  // - Container cell → enter the cell so child elements become individually
  //   selectable on the canvas (mirrors Container element behavior).
  if (
    el.type === 'table' &&
    lastClick.id === el.id &&
    lastClick.wasSelected &&
    now - lastClick.t < DBLCLICK_MS
  ) {
    const td = ev.target.closest('td,th');
    if (td) {
      lastClick = { id: null, t: 0, wasSelected: false };
      ev.preventDefault();
      const ri = parseInt(td.dataset.row, 10);
      const ci = parseInt(td.dataset.col, 10);
      if (Number.isFinite(ri) && Number.isFinite(ci)) {
        const cellModel = el.content?.rows?.[ri]?.cells?.[ci];
        if (cellModel?.mode === 'container') {
          enterContainerCell(el, ri, ci);
        } else {
          // Show the per-cell inspector (alignment/header/etc.) AND drop the
          // user straight into typing in the cell itself.
          activateCell(el, ri, ci);
          startCellEdit(el, ri, ci);
        }
      }
      return;
    }
  }
  // Text inline edit: same manual double-click trick so it fires on the very
  // first double-click (no select-first needed). We can't rely on the DOM
  // 'dblclick' event because selecting on the first click re-renders and
  // destroys the node before the browser would fire it.
  if (
    el.type === 'text' &&
    !ev.target.classList.contains('editing-text') &&
    lastClick.id === el.id &&
    now - lastClick.t < DBLCLICK_MS
  ) {
    lastClick = { id: null, t: 0, wasSelected: false };
    startTextEdit(ev, el);
    return;
  }
  // NOTE: code & mermaid inline-edit is handled by a capture-phase document
  // listener (see lastEditClick / startCodeEdit / startMermaidEdit), not here —
  // their large empty boxes make the per-node detector unreliable.
  lastClick = { id: el.id, t: now, wasSelected: wasSelectedBefore };

  // Active-cell cross-table behavior: clicking another element clears the
  // active cell. Clicking a *different* cell of the same table switches
  // the active cell directly (no second double-click needed).
  if (state.activeCell) {
    if (state.activeCell.tableID === el.id && el.type === 'table') {
      const td = ev.target.closest('td,th');
      if (td) {
        const ri = parseInt(td.dataset.row, 10);
        const ci = parseInt(td.dataset.col, 10);
        if (Number.isFinite(ri) && Number.isFinite(ci) &&
            (ri !== state.activeCell.row || ci !== state.activeCell.col)) {
          ev.preventDefault();
          activateCell(el, ri, ci);
          return;
        }
      }
    } else if (state.activeCell.tableID !== el.id) {
      state.activeCell = null;
    }
  }

  // Container-mode hit-test rules:
  //   - If we're inside container A and the click landed on A itself (its
  //     body, not a child): keep entered, deselect, and don't drag — A's
  //     events fire when no child caught the click first.
  //   - If we're inside A and the click landed on a different root element
  //     (not a child of A), exit container mode and select that element.
  //   - Children of A always get normal selection.
  const ownerInfo = findElementAndOwner(el.id);
  if (state.activeContainerID) {
    if (el.id === state.activeContainerID) {
      // Click on the container's own body — don't start a drag (would move
      // the container while we're trying to edit children). Just deselect
      // any child selection.
      state.selectedElID = null;
      state.selectedIDs = new Set();
      renderCanvas();
      renderInspector();
      return;
    }
    if (!ownerInfo || ownerInfo.container?.id !== state.activeContainerID) {
      // Root-level (or different container) — exit and fall through to
      // normal selection on the clicked element.
      state.activeContainerID = null;
    }
  }

  // Same rules but for an active container-cell. The "container's own body"
  // here is the table itself when no child caught the click first.
  if (state.activeContainerCell) {
    const acc = state.activeContainerCell;
    if (el.type === 'table' && el.id === acc.tableID) {
      // Click on the table itself (not on a child of the entered cell) —
      // stay entered, drop child selection so the cell inspector reappears,
      // and don't start a drag.
      state.selectedElID = null;
      state.selectedIDs = new Set();
      renderCanvas();
      renderInspector();
      return;
    }
    const insideThisCell = ownerInfo && ownerInfo.cellRef &&
      ownerInfo.cellRef.tableID === acc.tableID &&
      ownerInfo.cellRef.row === acc.row &&
      ownerInfo.cellRef.col === acc.col;
    if (!insideThisCell) {
      // Click landed outside the entered cell — exit and fall through.
      state.activeContainerCell = null;
    }
  }

  // Alt/Option drills into a group — selects just the clicked element.
  const skipGroup = ev.altKey;
  if (ev.shiftKey || ev.metaKey || ev.ctrlKey) {
    selectToggle(el.id, { skipGroup });
  } else if (!state.selectedIDs.has(el.id)) {
    selectOnly(el.id, { skipGroup });
  } else {
    // already in selection: keep multi-selection so we drag the group together
    state.selectedElID = el.id;
  }
  renderCanvas();
  renderInspector();
  startDrag(ev, el);
}

function startDrag(ev, el) {
  // With the timeline's playhead on a moment, a drag sets where the element
  // is at that moment (an action), never its start position.
  if (window.Timeline && Timeline.momentDrag(ev, el)) return;
  // Position-locked elements ignore user drag entirely. Actions/init actions
  // still write positions; the lock only suppresses the pointer-driven path.
  if (el.lockPosition) return;
  pushHistory();
  const startX = ev.clientX, startY = ev.clientY;
  // Snapshot original *visible* positions so the group moves together
  // even when some members have init-overridden positions. Use allElements
  // so container children are reachable by id alongside slide-root elements.
  // Locked members stay anchored: drop them so the rest of the selection
  // still drags as a group.
  const group = allElements()
    .filter(x => state.selectedIDs.has(x.el.id) && !x.el.lockPosition)
    .map(x => x.el);
  const originals = group.map(g => {
    const p = visiblePos(g);
    return { id: g.id, x: p.x, y: p.y };
  });
  let moved = false;
  // Dead-zone: a click with sub-threshold cursor movement should not register
  // as a drag. Otherwise a hand tremor on click nudges the element by 1–2 px
  // and dirties the slide. Measured in screen pixels so it stays consistent
  // across canvas zoom levels.
  const DRAG_THRESHOLD_PX = 4;
  function move(e) {
    if (!moved) {
      const sdx = e.clientX - startX;
      const sdy = e.clientY - startY;
      if (sdx * sdx + sdy * sdy < DRAG_THRESHOLD_PX * DRAG_THRESHOLD_PX) return;
      moved = true;
    }
    const dx = (e.clientX - startX) / state.scale;
    const dy = (e.clientY - startY) / state.scale;
    // Compute the snap offset based on the *primary* element only, then apply
    // the same shift to the whole group so relative layout is preserved.
    const primaryOrig = originals.find(o => o.id === el.id);
    let nx = Math.round(primaryOrig.x + dx);
    let ny = Math.round(primaryOrig.y + dy);
    let guidesToDraw = [];
    if (!e.altKey) {
      const snapped = snapPosition(el, nx, ny);
      nx = snapped.x;
      ny = snapped.y;
      guidesToDraw = snapped.guides;
    }
    const shiftX = nx - primaryOrig.x;
    const shiftY = ny - primaryOrig.y;
    for (const g of group) {
      const o = originals.find(o => o.id === g.id);
      const targetX = o.x + shiftX, targetY = o.y + shiftY;
      if (isLine(g)) {
        // Move the line by the delta from its current box origin (endpoints are
        // the source of truth; this also detaches any bindings).
        moveElementBy(g, targetX - g.position.x, targetY - g.position.y);
      } else {
        writeVisiblePos(g, targetX, targetY);
      }
    }
    renderCanvasRAF(true, () => {
      drawGuides(guidesToDraw);
      syncInspectorGeom(el);
    });
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    drawGuides([]);
    if (moved) commitDirty();
    else { popHistoryIfUnchanged(); renderCanvas(); }
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

// Rotate (dx,dy) given in canvas frame into the element-local (unrotated) frame.
function toLocal(dx, dy, deg) {
  const r = -deg * Math.PI / 180;
  const cos = Math.cos(r), sin = Math.sin(r);
  return { x: dx * cos - dy * sin, y: dx * sin + dy * cos };
}

// Inverse of toLocal — local-frame delta back into canvas frame.
function toWorld(dx, dy, deg) {
  const r = deg * Math.PI / 180;
  const cos = Math.cos(r), sin = Math.sin(r);
  return { x: dx * cos - dy * sin, y: dx * sin + dy * cos };
}

function startResize(ev, el, dir) {
  if (window.Timeline && Timeline.momentResize(ev, el, dir)) return;
  ev.stopPropagation();
  pushHistory();
  const startX = ev.clientX, startY = ev.clientY;
  // Read the *visible* (init-aware) geometry so resize matches what the
  // user grabbed. Writes go back through the same accessors.
  const op0 = visiblePos(el), os0 = visibleSize(el);
  const ow = os0.w, oh = os0.h;
  // Element rotates around its center, so the center in canvas frame stays put
  // unless we explicitly move it. We keep the OPPOSITE edge anchored:
  // the center moves halfway by the size delta, in the local frame, then
  // back-rotated to the canvas frame.
  const ocx = op0.x + ow / 2;
  const ocy = op0.y + oh / 2;
  const deg = el.transform.rotate || 0;

  function move(e) {
    const dxw = (e.clientX - startX) / state.scale;
    const dyw = (e.clientY - startY) / state.scale;
    // map screen delta into element-local frame so handle pulls "the corner"
    const local = toLocal(dxw, dyw, deg);

    let nw = ow, nh = oh;
    let centerShiftLocalX = 0, centerShiftLocalY = 0;
    if (dir.includes('r')) { nw = Math.max(10, ow + local.x); centerShiftLocalX =  (nw - ow) / 2; }
    if (dir.includes('l')) { nw = Math.max(10, ow - local.x); centerShiftLocalX = -(nw - ow) / 2; }
    if (dir.includes('b')) { nh = Math.max(10, oh + local.y); centerShiftLocalY =  (nh - oh) / 2; }
    if (dir.includes('t')) { nh = Math.max(10, oh - local.y); centerShiftLocalY = -(nh - oh) / 2; }

    // Lock ratio if either (a) Shift is held on a corner handle, or
    // (b) el.lockRatio is set. With (b), edge handles also lock — the orthogonal
    // axis is scaled proportionally and centered on the locked edge.
    const corner = (dir === 'tl' || dir === 'tr' || dir === 'bl' || dir === 'br');
    const lock = (e.shiftKey && corner) || (el.lockRatio && oh > 0 && ow > 0);
    if (lock) {
      const ratio = ow / oh;
      if (corner) {
        // pick the dominant axis based on pointer travel
        if (Math.abs(local.x / ow) > Math.abs(local.y / oh)) nh = nw / ratio;
        else nw = nh * ratio;
      } else if (dir === 'l' || dir === 'r') {
        // width-driven; height adjusts and the OPPOSITE-axis center stays put
        nh = nw / ratio;
        centerShiftLocalY = 0;
      } else {
        // 't' or 'b' — height-driven
        nw = nh * ratio;
        centerShiftLocalX = 0;
      }
      // recompute center shift on the dominant directions for corners
      if (dir.includes('r')) centerShiftLocalX =  (nw - ow) / 2;
      if (dir.includes('l')) centerShiftLocalX = -(nw - ow) / 2;
      if (dir.includes('b')) centerShiftLocalY =  (nh - oh) / 2;
      if (dir.includes('t')) centerShiftLocalY = -(nh - oh) / 2;
    }

    const world = toWorld(centerShiftLocalX, centerShiftLocalY, deg);
    let ncx = ocx + world.x;
    let ncy = ocy + world.y;
    let finalW = Math.round(nw);
    let finalH = Math.round(nh);
    let guidesToDraw = [];
    // Snap the moving edges to canvas/peer edges & centers, but only when the
    // element is axis-aligned and we're not in an aspect-locked resize (where
    // snapping one axis would desync the other). Alt holds the user out of
    // snap, matching the move-drag convention.
    if (deg === 0 && !lock && !e.altKey) {
      const nx0 = Math.round(ncx - finalW / 2);
      const ny0 = Math.round(ncy - finalH / 2);
      const sn = snapResize(el, dir, nx0, ny0, finalW, finalH);
      finalW = Math.round(sn.w);
      finalH = Math.round(sn.h);
      ncx = sn.x + finalW / 2;
      ncy = sn.y + finalH / 2;
      guidesToDraw = sn.guides;
    }
    writeVisibleSize(el, finalW, finalH);
    writeVisiblePos(el, Math.round(ncx - finalW / 2), Math.round(ncy - finalH / 2));
    renderCanvasRAF(true, () => {
      drawGuides(guidesToDraw);
      syncInspectorGeom(el);
    });
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    drawGuides([]);
    commitDirty();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

function startRotate(ev, el) {
  if (window.Timeline && Timeline.momentRotate(ev, el)) return;
  ev.stopPropagation();
  pushHistory();
  const scaler = $('canvas-scaler');
  const r = scaler.getBoundingClientRect();
  const vp = visiblePos(el), vs = visibleSize(el);
  const cx = r.left + (vp.x + vs.w / 2) * state.scale;
  const cy = r.top  + (vp.y + vs.h / 2) * state.scale;
  const startA = Math.atan2(ev.clientY - cy, ev.clientX - cx);
  const orig = el.transform.rotate || 0;
  function move(e) {
    const a = Math.atan2(e.clientY - cy, e.clientX - cx);
    let deg = orig + (a - startA) * 180 / Math.PI;
    if (e.shiftKey) deg = Math.round(deg / 15) * 15;
    el.transform.rotate = Math.round(deg);
    renderCanvasRAF(true, () => syncInspectorGeom(el));
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    commitDirty();
    renderInspector();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

// Double-click text → contenteditable inline edit.
function startTextEdit(ev, el) {
  ev.stopPropagation();
  const node = ev.currentTarget;
  const inner = node.querySelector('.el-text-inner');
  if (!inner) return;
  node.classList.add('editing');
  inner.classList.add('editing-text');
  inner.contentEditable = 'true';
  inner.textContent = el.content?.markdown || '';
  inner.focus();
  // Select all
  const sel = window.getSelection();
  const rng = document.createRange();
  rng.selectNodeContents(inner);
  sel.removeAllRanges();
  sel.addRange(rng);

  function finish() {
    el.content = el.content || {};
    const newText = inner.innerText.replace(/\r\n?/g, '\n');
    if (newText !== (el.content.markdown || '')) {
      el.content.markdown = newText;
      markDirty();
    }
    inner.contentEditable = 'false';
    inner.classList.remove('editing-text');
    inner.removeEventListener('blur', finish);
    inner.removeEventListener('keydown', onKey);
    renderCanvas();
  }
  function onKey(e) {
    if (e.key === 'Escape') { finish(); }
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); finish(); }
  }
  inner.addEventListener('blur', finish);
  inner.addEventListener('keydown', onKey);
}

// Double-click a markdown table cell → contenteditable inline edit, mirroring
// startTextEdit. The cell normally renders inlineMd(cell.markdown); while
// editing we swap in the raw markdown text and commit it back on finish.
// Called right after activateCell, which re-renders the canvas, so we wait a
// frame for the fresh <td> before grabbing it.
function startCellEdit(el, ri, ci) {
  requestAnimationFrame(() => {
    const cell = el.content?.rows?.[ri]?.cells?.[ci];
    if (!cell || cell.mode === 'container') return;
    const wrap = document.querySelector(`[data-id="${el.id}"]`);
    if (!wrap) return;
    const td = wrap.querySelector(
      `td[data-row="${ri}"][data-col="${ci}"], th[data-row="${ri}"][data-col="${ci}"]`
    );
    if (!td) return;

    // 'editing-text' doubles as the guard that makes onElementMouseDown ignore
    // clicks landing inside the active editor.
    td.classList.add('editing-text');
    td.contentEditable = 'true';
    td.textContent = cell.markdown || '';
    td.focus();
    const sel = window.getSelection();
    const rng = document.createRange();
    rng.selectNodeContents(td);
    sel.removeAllRanges();
    sel.addRange(rng);

    function finish() {
      const newText = td.innerText.replace(/\r\n?/g, '\n');
      if (newText !== (cell.markdown || '')) {
        cell.markdown = newText;
        markDirty();
      }
      td.contentEditable = 'false';
      td.classList.remove('editing-text');
      td.removeEventListener('blur', finish);
      td.removeEventListener('keydown', onKey);
      renderCanvas();
      renderInspector();
    }
    function onKey(e) {
      if (e.key === 'Escape') { finish(); }
      if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); finish(); }
    }
    td.addEventListener('blur', finish);
    td.addEventListener('keydown', onKey);
  });
}

// Double-click a code element → edit its source in place. We make the rendered
// <code> contentEditable, swap the Prism-highlighted spans for the raw source,
// and re-highlight via renderCanvas on commit. Mirrors startTextEdit; Tab
// inserts two spaces (handy for code) instead of moving focus. `node` is the
// element's .el-code DOM node (supplied by the double-click detector).
function startCodeEdit(el, node) {
  if (!node) return;
  const code = node.querySelector('pre > code');
  if (!code) return;
  node.classList.add('editing');
  code.classList.add('editing-text');
  code.contentEditable = 'true';
  code.spellcheck = false;
  // display:block + pre-wrap give predictable caret/line behavior while typing,
  // regardless of Prism's inline <code> defaults. renderCanvas rebuilds the node
  // on finish, so there's no inline style to clean up.
  code.style.display = 'block';
  code.style.whiteSpace = 'pre-wrap';
  code.style.outline = 'none';
  code.textContent = (el.content && el.content.source) || '';
  code.focus();
  const sel = window.getSelection();
  const rng = document.createRange();
  rng.selectNodeContents(code);
  sel.removeAllRanges();
  sel.addRange(rng);

  function finish() {
    el.content = el.content || {};
    const newText = code.innerText.replace(/\r\n?/g, '\n');
    if (newText !== (el.content.source || '')) {
      el.content.source = newText;
      markDirty();
    }
    code.contentEditable = 'false';
    code.classList.remove('editing-text');
    code.removeEventListener('blur', finish);
    code.removeEventListener('keydown', onKey);
    renderCanvas();
    renderInspector();
  }
  function onKey(e) {
    e.stopPropagation();
    if (e.key === 'Escape') { e.preventDefault(); finish(); return; }
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); finish(); return; }
    if (e.key === 'Tab') { e.preventDefault(); document.execCommand('insertText', false, '  '); }
  }
  code.addEventListener('blur', finish);
  code.addEventListener('keydown', onKey);
}

// Double-click a mermaid element → edit its source in place. The canvas normally
// shows the rendered diagram, so we replace the node's contents with a raw-source
// editor and re-render the diagram on commit (via renderCanvas → fillMermaid).
// `node` is the element's .el-mermaid DOM node (supplied by the detector).
function startMermaidEdit(el, node) {
  if (!node) return;
  node.classList.add('editing');
  node.innerHTML = '';
  const editor = document.createElement('div');
  editor.className = 'el-mermaid-edit editing-text';
  editor.contentEditable = 'true';
  editor.spellcheck = false;
  editor.textContent = (el.content && el.content.source) || '';
  node.appendChild(editor);
  editor.focus();
  const sel = window.getSelection();
  const rng = document.createRange();
  rng.selectNodeContents(editor);
  sel.removeAllRanges();
  sel.addRange(rng);

  function finish() {
    el.content = el.content || {};
    const newText = editor.innerText.replace(/\r\n?/g, '\n');
    if (newText !== (el.content.source || '')) {
      el.content.source = newText;
      markDirty();
    }
    editor.removeEventListener('blur', finish);
    editor.removeEventListener('keydown', onKey);
    renderCanvas();
    renderInspector();
  }
  function onKey(e) {
    e.stopPropagation();
    if (e.key === 'Escape') { e.preventDefault(); finish(); return; }
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); finish(); return; }
    if (e.key === 'Tab') { e.preventDefault(); document.execCommand('insertText', false, '  '); }
  }
  editor.addEventListener('blur', finish);
  editor.addEventListener('keydown', onKey);
}

// Robust double-click-to-edit for code & mermaid.
//
// These two element types render a large box that's mostly empty around their
// content (the code text, or the diagram shapes), so the per-node mousedown
// detector used by text/table is unreliable for them: selecting on the first
// click rebuilds the whole canvas, and the second mousedown frequently fails to
// reach the freshly-rebuilt node when it lands on empty box area — the symptom
// being "double-click only works on the characters, not on the box". Native
// 'dblclick' is no help either (the first click's re-render destroys the node,
// so the browser never fires it).
//
// A capture-phase listener on the document sidesteps all of that: it observes
// every mousedown before any node handler and is never torn down, so both clicks
// of a double-click are always seen no matter where in the box they land or how
// many times the canvas re-rendered in between. ev.timeStamp (real click time,
// not handler-run time) keeps the interval honest even when a heavy mermaid
// re-render delays handler execution.
let lastEditClick = { id: null, t: 0 };
document.addEventListener('mousedown', ev => {
  if (!(ev.target instanceof Element)) return;
  if (ev.target.closest('.handle')) return;        // resize handle, not an edit
  if (ev.target.closest('.editing-text')) return;  // already inside an editor
  const node = ev.target.closest('.el-code, .el-mermaid');
  if (!node) { lastEditClick = { id: null, t: 0 }; return; }
  const id = node.dataset.id;
  const found = id && findElementAndOwner(id);
  const el = found && found.el;
  if (!el) { lastEditClick = { id: null, t: 0 }; return; }
  const editable =
    (el.type === 'code' && !(el.content && el.content.dynamic)) ||
    el.type === 'mermaid';
  if (!editable) { lastEditClick = { id: null, t: 0 }; return; }
  const now = ev.timeStamp;
  if (lastEditClick.id === id && now - lastEditClick.t < DBLCLICK_MS) {
    // Second click → enter edit. Stop the event so the node's own mousedown
    // (selection + drag) never runs, and prevent the browser's text-selection /
    // focus default (we place the caret ourselves).
    lastEditClick = { id: null, t: 0 };
    ev.preventDefault();
    ev.stopPropagation();
    if (el.type === 'mermaid') startMermaidEdit(el, node);
    else startCodeEdit(el, node);
    return;
  }
  // First click → record it and let selection/drag proceed normally.
  lastEditClick = { id, t: now };
}, true);

// ---------- Inspector ----------

// Show each align/distribute/group button only when its action can do
// something for the current selection. Align works on 1+ (1 = align to
// canvas); distribute needs 3+ to be meaningful; group needs 2+; ungroup
// needs a grouped element in the selection.
function updateAlignBar() {
  const bar = $('align-bar');
  if (!bar) return;
  const sl = state.currentSlide;
  const sel = sl ? sl.elements.filter(e => state.selectedIDs.has(e.id)) : [];
  const n = sel.length;
  const show = (el, on) => { if (el) el.style.display = on ? '' : 'none'; };
  bar.querySelectorAll('button[data-align]').forEach(b => {
    const isDist = b.dataset.align === 'dist-h' || b.dataset.align === 'dist-v';
    show(b, isDist ? n >= 3 : n >= 1);
  });
  show($('btn-group'), n >= 2);
  show($('btn-ungroup'), sel.some(e => e.groupId));
  const arrange = $('btn-arrange');
  if (arrange) {
    arrange.disabled = n === 0;
    if (n === 0) $('arrange-menu').classList.remove('open');
  }
}

function renderInspector() {
  updateAlignBar();
  const ins = $('inspector');
  if (!state.currentSlide) {
    ins.innerHTML = '<div class="empty-msg">No slide selected.</div>';
    return;
  }
  const sl = state.currentSlide;

  // When a table cell is the active cell (markdown editor), replace the
  // whole inspector with cell-only controls.
  if (state.activeCell) {
    const tableEl = sl.elements.find(e => e.id === state.activeCell.tableID);
    if (tableEl && tableEl.type === 'table') {
      ins.innerHTML = cellInspectorHTML(tableEl, state.activeCell);
      wireCellInspector(tableEl, state.activeCell);
      return;
    }
    // Stale activeCell (table deleted, etc.) — clear and fall through.
    state.activeCell = null;
  }

  // When entered into a container cell, the inspector shows cell context by
  // default (mode toggle, background, clip). Selecting a child element of
  // that cell takes precedence and shows the child's inspector instead.
  if (state.activeContainerCell) {
    const acc = findContainerCell(state.activeContainerCell);
    if (acc) {
      const r = findElementAndOwner(state.selectedElID);
      const childSelected = r && r.cellRef &&
        r.cellRef.tableID === acc.tableEl.id &&
        r.cellRef.row === acc.row &&
        r.cellRef.col === acc.col;
      if (!childSelected) {
        ins.innerHTML = cellInspectorHTML(acc.tableEl, state.activeContainerCell);
        wireCellInspector(acc.tableEl, state.activeContainerCell);
        return;
      }
      // child selected → fall through to per-element inspector below.
    } else {
      state.activeContainerCell = null;
    }
  }

  const r = findElementAndOwner(state.selectedElID);
  const sel = r ? r.el : null;
  if (sel) {
    const multi = state.selectedIDs.size > 1
      ? `<div class="multi-banner">${state.selectedIDs.size} selected — inspector shows the primary; align/distribute applies to all.</div>`
      : '';
    ins.innerHTML = multi + elementInspectorHTML(sel);
    wireElementInspector(sel);
    wireElTabs(ins);
  } else {
    ins.innerHTML = slideInspectorHTML(sl);
    wireSlideInspector(sl);
  }
  wireNumSteppers(ins);
}

function cellInspectorHTML(tableEl, ec) {
  const row = tableEl.content?.rows?.[ec.row];
  const cell = row?.cells?.[ec.col] || {};
  const isContainer = cell.mode === 'container';
  // Mode toggle is always enabled. Switching preserves whatever the other
  // mode held in the JSON (markdown text is kept when switching to
  // container, child elements are kept when switching to markdown) — they
  // just stop being rendered until you switch back.
  const modeBlock = `
    <h3>Cell <span class="muted" style="font-weight:normal">(row ${ec.row + 1}, col ${ec.col + 1})</span> <span class="hdr-id" title="Table ID">${escHTML(tableEl.id || '')}</span></h3>
    <label>Mode</label>
    <div class="btn-group" id="cell-mode-grp">
      <button data-mode="markdown"  ${!isContainer ? 'class=active' : ''}>Markdown</button>
      <button data-mode="container" ${isContainer ? 'class=active' : ''}>Container</button>
    </div>
  `;

  if (isContainer) {
    const clip = cell.clipOverflow !== false;
    return `
      ${modeBlock}
      <div class="muted" style="font-size:12px;margin:6px 0 8px">
        Container cell. Double-click the cell on the canvas to enter it and
        place child elements; click outside or press Esc to exit.
      </div>
      <div style="margin-top:8px">
        <label>Background color</label>
        ${colorPickerHTML('cell-bg', cell.background || '', 'None')}
      </div>
      <div style="margin-top:8px">
        <label><input type="checkbox" id="cell-clip" ${clip ? 'checked' : ''}> Clip children to cell box</label>
      </div>
      <div style="margin-top:12px">
        <button id="cell-reset" style="width:100%;padding:6px;border-radius:3px;cursor:pointer">Reset cell styling</button>
      </div>
      <div style="margin-top:8px">
        <button id="cell-close" style="width:100%;padding:6px;border-radius:3px;cursor:pointer">Close cell editor</button>
      </div>
    `;
  }

  const h = cell.align || '';
  const v = cell.vAlign || '';
  return `
    ${modeBlock}
    <div class="muted" style="font-size:12px;margin:6px 0 8px">
      Edit cell markdown and styling here. Click outside the table or press Esc to return to the table inspector.
    </div>
    <label>Markdown</label>
    <textarea id="cell-md" style="min-height:120px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escHTML(cell.markdown || '')}</textarea>

    <label style="margin-top:8px">Horizontal align</label>
    <div class="btn-group" id="cell-h-grp">
      <button data-v=""       ${!h ? 'class=active' : ''}>Default</button>
      <button data-v="left"   ${h === 'left' ? 'class=active' : ''}>Left</button>
      <button data-v="center" ${h === 'center' ? 'class=active' : ''}>Center</button>
      <button data-v="right"  ${h === 'right' ? 'class=active' : ''}>Right</button>
    </div>

    <label style="margin-top:8px">Vertical align</label>
    <div class="btn-group" id="cell-v-grp">
      <button data-v=""       ${!v ? 'class=active' : ''}>Default</button>
      <button data-v="top"    ${v === 'top' ? 'class=active' : ''}>Top</button>
      <button data-v="middle" ${v === 'middle' ? 'class=active' : ''}>Middle</button>
      <button data-v="bottom" ${v === 'bottom' ? 'class=active' : ''}>Bottom</button>
    </div>

    <div class="grid-2" style="margin-top:8px">
      <div><label>Font size</label>${fontSizeInputHTML('cell-fs', cell.fontSize, 'default')}</div>
      <div><label>Text color</label>${colorPickerHTML('cell-col', cell.color || '', 'Default')}</div>
    </div>
    <div style="margin-top:8px">
      <label>Font family</label>
      ${fontFamilyPickerHTML('cell-ff', cell.fontFamily || '')}
    </div>
    <div style="margin-top:8px">
      <label>Background color</label>
      ${colorPickerHTML('cell-bg', cell.background || '', 'None')}
    </div>

    <div style="margin-top:12px">
      <button id="cell-reset" style="width:100%;padding:6px;border-radius:3px;cursor:pointer">Reset to table defaults</button>
    </div>
    <div style="margin-top:8px">
      <button id="cell-close" style="width:100%;padding:6px;border-radius:3px;cursor:pointer">Close cell editor</button>
    </div>
  `;
}

function wireCellInspector(tableEl, ec) {
  const row = tableEl.content?.rows?.[ec.row];
  if (!row || !Array.isArray(row.cells)) return;
  const cell = row.cells[ec.col] || (row.cells[ec.col] = { markdown: '' });
  const isContainer = cell.mode === 'container';

  // Mode toggle: switching is always allowed. The other mode's data is
  // retained in the JSON (cell.markdown when in container mode, cell.elements
  // when in markdown mode) so toggling back restores it without prompting.
  $('cell-mode-grp').querySelectorAll('button').forEach(b => {
    b.onclick = () => {
      const next = b.dataset.mode;
      if (next === 'container') {
        cell.mode = 'container';
        if (!Array.isArray(cell.elements)) cell.elements = [];
      } else {
        delete cell.mode;
      }
      markDirty();
      renderCanvas();
      renderInspector();
    };
  });

  if (isContainer) {
    wireColorPicker('cell-bg', val => {
      if (val) cell.background = val; else delete cell.background;
      markDirty();
      renderCanvas();
    });
    $('cell-clip').onchange = () => {
      cell.clipOverflow = $('cell-clip').checked;
      markDirty();
      renderCanvas();
    };
    $('cell-reset').onclick = () => {
      delete cell.background;
      delete cell.clipOverflow;
      markDirty();
      renderCanvas();
      renderInspector();
    };
    $('cell-close').onclick = () => clearActiveCell();
    return;
  }

  // Markdown-mode wiring (unchanged from before).
  $('cell-md').oninput = () => {
    cell.markdown = $('cell-md').value;
    markDirty();
    renderElementRAF(tableEl);
  };

  $('cell-h-grp').querySelectorAll('button').forEach(b => {
    b.onclick = () => {
      const v = b.dataset.v;
      if (v) cell.align = v; else delete cell.align;
      markDirty();
      renderCanvas();
      renderInspector();
    };
  });

  $('cell-v-grp').querySelectorAll('button').forEach(b => {
    b.onclick = () => {
      const v = b.dataset.v;
      if (v) cell.vAlign = v; else delete cell.vAlign;
      markDirty();
      renderCanvas();
      renderInspector();
    };
  });

  wireFontSizeInput('cell-fs', v => {
    if (v) cell.fontSize = v; else delete cell.fontSize;
    markDirty();
    renderCanvas();
  });

  wireColorPicker('cell-col', val => {
    if (val) cell.color = val; else delete cell.color;
    markDirty();
    renderCanvas();
  });

  wireFontFamilyPicker('cell-ff', val => {
    if (val) cell.fontFamily = val; else delete cell.fontFamily;
    markDirty();
    renderCanvas();
  });

  wireColorPicker('cell-bg', val => {
    if (val) cell.background = val; else delete cell.background;
    markDirty();
    renderCanvas();
  });

  $('cell-reset').onclick = () => {
    delete cell.align;
    delete cell.vAlign;
    delete cell.color;
    delete cell.background;
    delete cell.fontSize;
    delete cell.fontFamily;
    markDirty();
    renderCanvas();
    renderInspector();
  };

  $('cell-close').onclick = () => clearActiveCell();
}

// Canvas-size presets shown in the Deck inspector dropdown. The 16:9 family
// (FHD/2K/4K) leads because that's the recommended path; 16:10 and A4 stay
// as escape hatches. Keep in sync with model.CanvasPresets in model/canvas.go.
const CANVAS_PRESETS = [
  { w: 1920, h: 1080, label: 'FHD / 16:9 (1920×1080)' },
  { w: 2560, h: 1440, label: '2K / 16:9 (2560×1440)' },
  { w: 3840, h: 2160, label: '4K / 16:9 (3840×2160)' },
  { w: 1600, h: 1200, label: '4:3 (1600×1200)' },
  { w: 1620, h: 1080, label: '3:2 (1620×1080)' },
  { w: 2560, h: 1080, label: 'Ultrawide / 21:9 (2560×1080)' },
  { w: 1920, h: 1200, label: '16:10 (1920×1200)' },
  { w: 2100, h: 2970, label: 'A4 Portrait (2100×2970)' },
  { w: 2970, h: 2100, label: 'A4 Landscape (2970×2100)' },
];

// rescaleCanvasFromPicker is wired to the Deck-inspector canvas-size <select>.
// It confirms with the user, flushes any pending edits (so the rescale isn't
// racing the autosave), then asks the server to rewrite every slide's
// coordinates and px-valued fields. On success we refresh local state from
// the server's response — the editor's autosave path keeps treating the
// (now rescaled) current slide as authoritative.
async function rescaleCanvasFromPicker(d) {
  const sel = $('d-canvas-size');
  const parts = sel.value.split('x');
  const w = parseInt(parts[0], 10), h = parseInt(parts[1], 10);
  const oldW = d.canvas?.width || 0, oldH = d.canvas?.height || 0;
  if (!w || !h || (w === oldW && h === oldH)) return;

  const ok = confirm(
    `Resize canvas from ${oldW}×${oldH} to ${w}×${h}?\n\n` +
    `All element positions, sizes, and px-valued font sizes / paddings / strokes will be ` +
    `rescaled across every slide so the layout fits the new canvas.\n\n` +
    `OK = rescale\nCancel = keep ${oldW}×${oldH}`
  );
  if (!ok) {
    sel.value = `${oldW}x${oldH}`;
    return;
  }

  // Flush in-flight edits so the server has the latest slide JSON before it
  // walks every slide on disk. saveNow is a no-op if nothing is dirty.
  if (state.dirty) {
    try { await saveNow(); } catch (e) { /* surfaced by saveNow's own UI */ }
  }

  let res;
  try {
    res = await af('/api/deck/canvas', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ width: w, height: h }),
    });
  } catch (e) {
    alert('Canvas resize failed: ' + e.message);
    sel.value = `${oldW}x${oldH}`;
    return;
  }
  if (!res.ok) {
    alert('Canvas resize failed: ' + res.status);
    sel.value = `${oldW}x${oldH}`;
    return;
  }
  state.deck = await res.json();
  state.slideIDs = state.deck.slides || [];

  // Reload the current slide so the inspector and canvas reflect rescaled
  // coordinates instead of the pre-rescale snapshot in memory.
  if (state.currentID) {
    state.currentSlide = await api.slide(state.currentID);
    state.currentSlideVersion = state.currentSlide.version || 0;
    resetHistoryToCurrent();
  }
  fitCanvas();
  renderCanvas();
  renderInspector();
  // Canvas size lives in the floating Deck panel; refresh it so the dropdown
  // reflects the new size (and so any other deck-level fields the server
  // touched come back current too).
  renderDeckPanel();
  await refreshThumbs();
}

function canvasSizeOptionsHTML(canvas) {
  const cw = canvas?.width, ch = canvas?.height;
  const known = CANVAS_PRESETS.some(p => p.w === cw && p.h === ch);
  const options = CANVAS_PRESETS.map(p => {
    const sel = (cw === p.w && ch === p.h) ? 'selected' : '';
    return `<option value="${p.w}x${p.h}" ${sel}>${p.label}</option>`;
  });
  // Surface custom sizes (e.g. legacy decks at 1920×1200 before the preset
  // list changed) so the dropdown shows the truth.
  if (!known && cw && ch) {
    options.unshift(`<option value="${cw}x${ch}" selected>Custom (${cw}×${ch})</option>`);
  }
  return options.join('');
}

function slideInspectorHTML(sl) {
  return `
    <h3>Slide <span class="hdr-id" title="Slide ID">${escHTML(sl.id || '')}</span></h3>
    <div class="row"><div style="flex:1">
      <label>Title</label>
      <input type="text" id="i-title" value="${escAttr(sl.title || '')}">
    </div></div>
    <div class="row"><div style="flex:1">
      <label style="cursor:pointer"><input type="checkbox" id="i-template" ${sl.template ? 'checked' : ''}> Template for new slides</label>
      <div class="empty-msg" style="margin-top:2px">When checked, this slide is offered as a starting point in the "+" add-slide picker.</div>
    </div></div>
    <div class="row"><div style="flex:1">
      <label>Background color</label>
      ${colorPickerHTML('i-bg', sl.background?.color || '#ffffff')}
    </div></div>
    <div class="row"><div style="flex:1">
      <label>Outside (letterbox) color</label>
      ${colorPickerHTML('i-outside', sl.outsideColor || '', 'Default (deck)')}
      <div class="empty-msg">Color of the area around the canvas in the viewer, for this slide only. Empty = use the deck letterbox color.</div>
    </div></div>
    <div class="row"><div style="flex:1">
      <label>Background image (asset path or URL)</label>
      <div class="inline-pick">
        <input type="text" id="i-bgimg" value="${escAttr(sl.background?.image || '')}">
        <button id="i-bg-browse" type="button" title="Pick from assets/">Browse…</button>
      </div>
    </div></div>
    <div class="row"><div style="flex:1">
      <label>Custom CSS (slide background)</label>
      <textarea id="i-customcss" rows="3" placeholder="background-image: radial-gradient(circle at bottom center, #0c2244 20%, #000000 100%);">${escHTML(sl.customCSS || '')}</textarea>
      <div class="empty-msg">Declarations only (no selectors). Applied to the slide canvas root, after Background color/image and after the deck Theme custom CSS — so this wins.</div>
    </div></div>
    <div class="row"><div style="flex:1">
      <label>Notes</label>
      <textarea id="i-notes">${escHTML(sl.notes || '')}</textarea>
    </div></div>
    <h3 style="margin-top:16px">Transition (on enter)</h3>
    <div class="row"><div style="flex:1">
      <label>Type</label>
      <select id="i-tr-type">
        <option value="" ${!sl.transition?.type ? 'selected' : ''}>Default (deck)</option>
        <option value="none" ${sl.transition?.type === 'none' ? 'selected' : ''}>Off (no transition)</option>
        <option value="fade" ${sl.transition?.type === 'fade' ? 'selected' : ''}>Fade</option>
        <option value="slide-left" ${sl.transition?.type === 'slide-left' ? 'selected' : ''}>Slide left</option>
        <option value="slide-right" ${sl.transition?.type === 'slide-right' ? 'selected' : ''}>Slide right</option>
        <option value="zoom-in" ${sl.transition?.type === 'zoom-in' ? 'selected' : ''}>Zoom in</option>
        <option value="zoom-out" ${sl.transition?.type === 'zoom-out' ? 'selected' : ''}>Zoom out</option>
      </select>
    </div></div>
    <div id="i-tr-extra" style="display:${sl.transition?.type && sl.transition.type !== 'none' ? 'block' : 'none'}">
      <div class="grid-2" style="margin-top:6px">
        <div><label>Duration (ms)</label><input type="number" id="i-tr-dur" min="50" max="2000" step="50" value="${sl.transition?.duration || 400}"></div>
        <div><label>Easing</label>
          <select id="i-tr-ease">
            <option value="ease" ${(sl.transition?.easing || 'ease') === 'ease' ? 'selected' : ''}>ease</option>
            <option value="linear" ${sl.transition?.easing === 'linear' ? 'selected' : ''}>linear</option>
            <option value="ease-in" ${sl.transition?.easing === 'ease-in' ? 'selected' : ''}>ease-in</option>
            <option value="ease-out" ${sl.transition?.easing === 'ease-out' ? 'selected' : ''}>ease-out</option>
            <option value="ease-in-out" ${sl.transition?.easing === 'ease-in-out' ? 'selected' : ''}>ease-in-out</option>
          </select>
        </div>
      </div>
    </div>
    <h3 style="margin-top:16px">Animations</h3>
    <div class="row"><div style="flex:1">
      <label style="cursor:pointer"><input type="checkbox" id="i-loop-actions" ${sl.loopActions ? 'checked' : ''}> Loop on-load animations</label>
      <div class="empty-msg" style="margin-top:2px">In the viewer, the on-load timeline (auto actions and what runs after/with them) starts over each time it finishes. The first click stops the loop; leaving the slide stops it too. Add a pause at the end to hold the final state for a moment.</div>
    </div></div>
    <h3 style="margin-top:16px">Elements (${sl.elements.length})</h3>
    <div class="empty-msg">Click an element to edit it. Use + Element on the canvas toolbar to add.</div>

    <div class="empty-msg" style="margin-top:14px">Deck-wide settings (author, theme, canvas, default transition) live in the floating <b>Deck</b> panel — open it from the canvas toolbar.</div>
  `;
}

// Prism syntax themes shown in both the deck-wide and per-element pickers.
// Order is rough: light themes first, then dark, then specialty. Names are
// the on-disk filename stems (without the .min.css suffix); we serve them
// from /static/prism/<name>.min.css. Adding a theme here is enough — the
// scoped-loader fetches whatever file the dropdown selects.
const CODE_THEMES = [
  { value: 'prism',                              label: 'Default (Light)' },
  { value: 'prism-coy',                          label: 'Coy (Light)' },
  { value: 'prism-coy-without-shadows',          label: 'Coy without shadows (Light)' },
  { value: 'prism-solarizedlight',               label: 'Solarized Light' },
  { value: 'prism-ghcolors',                     label: 'GH Colors (Light)' },
  { value: 'prism-vs',                           label: 'Visual Studio (Light)' },
  { value: 'prism-material-light',               label: 'Material Light' },
  { value: 'prism-one-light',                    label: 'One Light' },
  { value: 'prism-duotone-light',                label: 'Duotone Light' },
  { value: 'prism-coldark-cold',                 label: 'Coldark Cold (Light)' },
  { value: 'prism-base16-ateliersulphurpool-light', label: 'Atelier Sulphurpool (Light)' },
  { value: 'prism-tomorrow',                     label: 'Tomorrow (Dark)' },
  { value: 'prism-okaidia',                      label: 'Okaidia (Dark)' },
  { value: 'prism-twilight',                     label: 'Twilight (Dark)' },
  { value: 'prism-dark',                         label: 'Dark' },
  { value: 'prism-vsc-dark-plus',                label: 'VS Code Dark+' },
  { value: 'prism-one-dark',                     label: 'One Dark' },
  { value: 'prism-atom-dark',                    label: 'Atom Dark' },
  { value: 'prism-darcula',                      label: 'Darcula (JetBrains)' },
  { value: 'prism-dracula',                      label: 'Dracula' },
  { value: 'prism-nord',                         label: 'Nord' },
  { value: 'prism-night-owl',                    label: 'Night Owl' },
  { value: 'prism-material-dark',                label: 'Material Dark' },
  { value: 'prism-material-oceanic',             label: 'Material Oceanic' },
  { value: 'prism-gruvbox-dark',                 label: 'Gruvbox Dark' },
  { value: 'prism-gruvbox-light',                label: 'Gruvbox Light' },
  { value: 'prism-solarized-dark-atom',          label: 'Solarized Dark (Atom)' },
  { value: 'prism-coldark-dark',                 label: 'Coldark Dark' },
  { value: 'prism-lucario',                      label: 'Lucario' },
  { value: 'prism-hopscotch',                    label: 'Hopscotch' },
  { value: 'prism-pojoaque',                     label: 'Pojoaque' },
  { value: 'prism-xonokai',                      label: 'Xonokai' },
  { value: 'prism-z-touch',                      label: 'Z-Touch' },
  { value: 'prism-cb',                           label: 'CB' },
  { value: 'prism-a11y-dark',                    label: 'A11y Dark' },
  { value: 'prism-shades-of-purple',             label: 'Shades of Purple' },
  { value: 'prism-synthwave84',                  label: 'Synthwave 84' },
  { value: 'prism-holi-theme',                   label: 'Holi' },
  { value: 'prism-duotone-dark',                 label: 'Duotone Dark' },
  { value: 'prism-duotone-earth',                label: 'Duotone Earth' },
  { value: 'prism-duotone-forest',               label: 'Duotone Forest' },
  { value: 'prism-duotone-sea',                  label: 'Duotone Sea' },
  { value: 'prism-duotone-space',                label: 'Duotone Space' },
];

// Build <option> markup for a code-theme <select>. When `useDeckDefault` is
// truthy a "Use deck theme" sentinel option (value="") is prepended — only
// shown in the per-element picker. Treats an empty `selected` for the
// deck-wide picker as "prism" so the default highlights correctly.
function codeThemeOptionsHTML(selected, useDeckDefault) {
  const sel = selected || (useDeckDefault ? '' : 'prism');
  let html = '';
  if (useDeckDefault) {
    html += `<option value="" ${sel === '' ? 'selected' : ''}>Use deck theme</option>`;
  }
  for (const t of CODE_THEMES) {
    html += `<option value="${t.value}" ${sel === t.value ? 'selected' : ''}>${t.label}</option>`;
  }
  return html;
}

// Wire ‹ / › arrow buttons to step the selection of a <select> by ±1, wrapping
// at the ends. Fires the select's existing onchange/dispatched 'change' event
// so the original handler does the live preview & dirty marking.
function wireSelectArrows(selectId, prevBtnId, nextBtnId) {
  const sel = document.getElementById(selectId);
  const prev = document.getElementById(prevBtnId);
  const next = document.getElementById(nextBtnId);
  if (!sel || !prev || !next) return;
  const step = (delta) => {
    const n = sel.options.length;
    if (n === 0) return;
    sel.selectedIndex = ((sel.selectedIndex + delta) % n + n) % n;
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  };
  prev.onclick = () => step(-1);
  next.onclick = () => step(+1);
}

// Body of the floating Deck-settings panel. The author/theme/canvas/
// transition controls used to live at the bottom of the slide inspector;
// they're factored out so the panel can show them without needing a slide
// to be selected.
//
// The fields are split over tabs. Every tab's fields stay in the DOM (hidden
// sections), so wireDeckSettings wires them all the same way.
const DECK_TABS = [
  ['general',  'General'],
  ['theme',    'Theme'],
  ['code',     'Code & terminal'],
  ['diagrams', 'Diagrams'],
  ['vars',     'Variables'],
];
const DECK_TAB_KEY = 'slides:editor:deckTab';
function currentDeckTab() {
  let t = '';
  try { t = localStorage.getItem(DECK_TAB_KEY) || ''; } catch {}
  return DECK_TABS.some(([k]) => k === t) ? t : DECK_TABS[0][0];
}
function wireDeckTabs(root) {
  root.querySelectorAll('[data-deck-tab]').forEach(btn => {
    btn.onclick = () => {
      const k = btn.dataset.deckTab;
      try { localStorage.setItem(DECK_TAB_KEY, k); } catch {}
      root.querySelectorAll('[data-deck-tab]').forEach(b => b.setAttribute('aria-selected', String(b === btn)));
      root.querySelectorAll('[data-deck-sec]').forEach(sec => { sec.hidden = sec.dataset.deckSec !== k; });
    };
  });
}
function deckSettingsHTML(d) {
  const tab = currentDeckTab();
  return `
    <div class="deck-tabs" role="tablist">
      ${DECK_TABS.map(([k, label]) => `<button type="button" class="deck-tab" role="tab" data-deck-tab="${k}" aria-selected="${tab === k}">${label}</button>`).join('')}
    </div>
    <section class="deck-tab-sec" data-deck-sec="general" ${tab === 'general' ? '' : 'hidden'}>
      <div class="row"><div style="flex:1">
        <label>Author</label>
        <input type="text" id="d-author" value="${escAttr(d.author || '')}">
      </div></div>
      <div class="row" style="margin-top:6px"><div style="flex:1">
        <label>Canvas Format</label>
        <select id="d-canvas-size">
          ${canvasSizeOptionsHTML(d.canvas)}
        </select>
        <div class="empty-msg">Changing this rescales every slide's coordinates and px-valued sizes to fit the new canvas.</div>
      </div></div>
      <div class="row" style="margin-top:6px"><div style="flex:1">
        <label><input type="checkbox" id="d-show-num" ${d.showSlideNumbers ? 'checked' : ''}> Show slide numbers</label>
      </div></div>
      <h4 style="margin-top:14px">Default transition</h4>
      <div class="empty-msg">Used for slides set to "Default (deck)". A per-slide transition still overrides this.</div>
      <div class="row"><div style="flex:1">
        <label>Type</label>
        <select id="d-tr-type">
          <option value="" ${!d.transition?.type || d.transition.type === 'none' ? 'selected' : ''}>None</option>
          <option value="fade" ${d.transition?.type === 'fade' ? 'selected' : ''}>Fade</option>
          <option value="slide-left" ${d.transition?.type === 'slide-left' ? 'selected' : ''}>Slide left</option>
          <option value="slide-right" ${d.transition?.type === 'slide-right' ? 'selected' : ''}>Slide right</option>
          <option value="zoom-in" ${d.transition?.type === 'zoom-in' ? 'selected' : ''}>Zoom in</option>
          <option value="zoom-out" ${d.transition?.type === 'zoom-out' ? 'selected' : ''}>Zoom out</option>
        </select>
      </div></div>
      <div id="d-tr-extra" style="display:${d.transition?.type && d.transition.type !== 'none' ? 'block' : 'none'}">
        <div class="grid-2" style="margin-top:6px">
          <div><label>Duration (ms)</label><input type="number" id="d-tr-dur" min="50" max="2000" step="50" value="${d.transition?.duration || 400}"></div>
          <div><label>Easing</label>
            <select id="d-tr-ease">
              <option value="ease" ${(d.transition?.easing || 'ease') === 'ease' ? 'selected' : ''}>ease</option>
              <option value="linear" ${d.transition?.easing === 'linear' ? 'selected' : ''}>linear</option>
              <option value="ease-in" ${d.transition?.easing === 'ease-in' ? 'selected' : ''}>ease-in</option>
              <option value="ease-out" ${d.transition?.easing === 'ease-out' ? 'selected' : ''}>ease-out</option>
              <option value="ease-in-out" ${d.transition?.easing === 'ease-in-out' ? 'selected' : ''}>ease-in-out</option>
            </select>
          </div>
        </div>
      </div>
    </section>
    <section class="deck-tab-sec" data-deck-sec="theme" ${tab === 'theme' ? '' : 'hidden'}>
      <div class="grid-2">
        <div><label>Theme bg</label>${colorPickerHTML('d-theme-bg', d.theme?.background || '#ffffff')}</div>
        <div><label>Theme color</label>${colorPickerHTML('d-theme-col', d.theme?.color || '#222222')}</div>
      </div>
      <div class="row" style="margin-top:6px"><div style="flex:1">
        <label>Outside (letterbox) color</label>
        ${colorPickerHTML('d-theme-outside', d.theme?.outsideColor || '', 'Default (#111 viewer / #555 print)')}
        <div class="empty-msg">Painted around the slide when the viewer or print page is a different aspect ratio than the canvas.</div>
      </div></div>
      <div class="row" style="margin-top:6px"><div style="flex:1">
        <label>Outside custom CSS</label>
        <textarea id="d-theme-outside-customcss" rows="3" placeholder="background-image: radial-gradient(circle at top, #222, #000);">${escHTML(d.theme?.outsideCustomCSS || '')}</textarea>
        <div class="empty-msg">Declarations only. Applied to the letterbox area on viewer and print, after Outside color — so this wins.</div>
      </div></div>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Theme font family</label>
          ${fontFamilyPickerHTML('d-theme-ff', d.theme?.fontFamily)}
        </div>
        <div>
          <label>Default font size</label>
          ${fontSizeInputHTML('d-theme-fs', d.theme?.fontSize, '64px')}
        </div>
      </div>
      <div class="row" style="margin-top:6px"><div style="flex:1">
        <label>Theme custom CSS (all slides)</label>
        <textarea id="d-theme-customcss" rows="3" placeholder="background-image: radial-gradient(circle at bottom center, #0c2244 20%, #000000 100%);">${escHTML(d.theme?.customCSS || '')}</textarea>
        <div class="empty-msg">Declarations only. Applied to every slide's canvas root. A per-slide custom CSS is appended afterwards and overrides this.</div>
      </div></div>
    </section>
    <section class="deck-tab-sec" data-deck-sec="code" ${tab === 'code' ? '' : 'hidden'}>
      <div class="row" style="margin-top:6px"><div style="flex:1">
        <label>Code Theme (Syntax)</label>
        <div class="theme-picker-row">
          <button type="button" id="d-theme-code-prev" class="theme-arrow" title="Previous theme">‹</button>
          <select id="d-theme-code">
            ${codeThemeOptionsHTML(d.theme?.codeTheme, false)}
          </select>
          <button type="button" id="d-theme-code-next" class="theme-arrow" title="Next theme">›</button>
        </div>
      </div></div>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Terminal font family</label>
          ${fontFamilyPickerHTML('d-theme-tff', d.theme?.terminalFontFamily, FONT_PICKER_DEFAULT_MONO)}
        </div>
        <div>
          <label>Terminal font size</label>
          ${fontSizeInputHTML('d-theme-tfs', d.theme?.terminalFontSize, '64px')}
        </div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Run button text</label>
          <input type="text" id="d-theme-runlabel" value="${escAttr(d.theme?.runLabel || '')}" placeholder="▶ Run">
        </div>
        <div>
          <label>Stop button text</label>
          <input type="text" id="d-theme-stoplabel" value="${escAttr(d.theme?.stopLabel || '')}" placeholder="■ Stop">
        </div>
      </div>
      <div class="row"><div style="flex:1">
        <div class="empty-msg">Deck-wide defaults for <code>terminal</code> elements that don't set their own. "Default" is the embedded Liberation Mono (export-safe on any OS). A per-terminal font/size still overrides this.</div>
      </div></div>
      <div class="row" style="margin-top:6px"><div style="flex:1">
        <label><input type="checkbox" id="d-tc-persist" ${(d.tempContext == null || d.tempContext.persistent) ? 'checked' : ''}> Reuse the same <code>slides-&lt;id&gt;</code> tmp folder across restarts</label>
        <div class="empty-msg">Affects terminal runs that use <em>useTmp</em> with a named shared context. When on, the deck remembers the folder id in <code>deck.json</code> so context files survive a server stop/start. When off, every boot picks a fresh throwaway folder.</div>
        <div style="display:flex;gap:8px;align-items:center;margin-top:6px">
          <button type="button" id="d-tc-reset">Reset tmp context</button>
          <span id="d-tc-status" class="empty-msg" style="margin:0">${d.tempContext && d.tempContext.id ? 'current id: ' + escHTML(d.tempContext.id) : 'no folder allocated yet'}</span>
        </div>
      </div></div>
      <div class="row" style="margin-top:10px"><div style="flex:1">
        <label><input type="checkbox" id="d-us-on" ${d.uniqueSession && d.uniqueSession.enabled ? 'checked' : ''}> Unique session per user</label>
        <div class="empty-msg">Each user gets a private copy of <code>assets/</code> and their own named tmp contexts, kept until the server stops. Every terminal run happens there and is visible only to the person who ran it (no broadcast, no replay), so admins never clash.</div>
        <label style="margin-top:6px">Identify users by header (optional)</label>
        <input id="d-us-header" placeholder="empty: logged-in user · e.g. X-Remote-User" value="${escHTML((d.uniqueSession && d.uniqueSession.header) || '')}">
      </div></div>
    </section>
    <section class="deck-tab-sec" data-deck-sec="diagrams" ${tab === 'diagrams' ? '' : 'hidden'}>
      <div class="row" style="margin-top:6px">
        <div style="flex:1"><label>Mermaid theme</label>
          <select id="d-mermaid-theme">${mermaidOptionsHTML(MERMAID_THEMES.filter(t => t !== 'default'), d.theme?.mermaidTheme, 'default')}</select></div>
        <div style="flex:1"><label>Mermaid look</label>
          <select id="d-mermaid-look">${mermaidOptionsHTML(MERMAID_LOOKS.filter(o => o.value !== 'classic'), d.theme?.mermaidLook, 'Classic')}</select></div>
        <div style="flex:1"><label>Mermaid layout</label>
          <select id="d-mermaid-layout">${mermaidOptionsHTML(MERMAID_LAYOUTS, d.theme?.mermaidLayout, 'Auto')}</select></div>
      </div>
      <div class="row"><div style="flex:1">
        <div class="empty-msg">Deck-wide defaults for <code>mermaid</code> elements left on "Deck default". Auto layout keeps dagre for flowchart/class/state/ER and each other diagram type's own layout.</div>
      </div></div>
    </section>
    <section class="deck-tab-sec" data-deck-sec="vars" ${tab === 'vars' ? '' : 'hidden'}>
      <div id="d-vars"></div>
      <div class="row" style="margin-top:6px"><button type="button" id="d-var-add">+ Add variable</button></div>
      <div class="row"><div style="flex:1">
        <div class="empty-msg">Write <code>{{deck.name}}</code> or <code>{{deck.name|fallback}}</code> in a text, code or terminal element that has session placeholders on. Every viewer, print and export gets the same value.</div>
      </div></div>
    </section>
  `;
}

// Deck variables: {{deck.<name>}} tokens. Grammar mirrors model/vars.go.
const DECK_VAR_RE = /\{\{\s*deck\.([A-Za-z0-9_.-]+)\s*(?:\|([^{}]*))?\}\}/g;
function expandDeckVars(s) {
  const vars = (state.deck && state.deck.vars) || {};
  s = String(s || '');
  // A value may use other deck variables; the pass limit stops circles.
  for (let i = 0; i < 5; i++) {
    if (s.indexOf('{{') === -1) return s;
    const next = s.replace(DECK_VAR_RE, (_, k, fb) => vars[k] || (fb || '').trim());
    if (next === s) return s;
    s = next;
  }
  // Leftover circular tokens are dropped, not shown raw.
  return s.replace(DECK_VAR_RE, '');
}
function wireDeckVars(d) {
  // Rows keep their order and half-typed names; d.vars gets the named ones.
  const rows = Object.entries(d.vars || {});
  const sync = () => {
    const vars = {};
    rows.forEach(([k, v]) => { if (k) vars[k] = v; });
    if (Object.keys(vars).length) d.vars = vars; else delete d.vars;
    markDirty(); renderCanvas();
  };
  const draw = () => {
    $('d-vars').innerHTML = rows.map(([k, v], i) => `
      <div class="row" style="margin-top:6px;gap:6px;align-items:center">
        <input type="text" style="flex:1" data-var-name="${i}" placeholder="name" aria-label="Variable name" value="${escAttr(k)}">
        <input type="text" style="flex:2" data-var-value="${i}" placeholder="value" aria-label="Variable value" value="${escAttr(v)}">
        <button type="button" data-var-del="${i}" title="Remove variable" aria-label="Remove variable">&times;</button>
      </div>`).join('');
    $('d-vars').querySelectorAll('[data-var-name]').forEach(inp => {
      inp.oninput = () => {
        inp.value = inp.value.replace(/[^A-Za-z0-9_.-]/g, '');
        rows[+inp.dataset.varName][0] = inp.value; sync();
      };
    });
    $('d-vars').querySelectorAll('[data-var-value]').forEach(inp => {
      inp.oninput = () => { rows[+inp.dataset.varValue][1] = inp.value; sync(); };
    });
    $('d-vars').querySelectorAll('[data-var-del]').forEach(btn => {
      btn.onclick = () => { rows.splice(+btn.dataset.varDel, 1); sync(); draw(); };
    });
  };
  $('d-var-add').onclick = () => { rows.push(['', '']); draw(); $('d-vars').querySelector('[data-var-name="' + (rows.length - 1) + '"]').focus(); };
  draw();
}

function wireSlideInspector(sl) {
  $('i-title').oninput = () => {
    sl.title = $('i-title').value;
    // Keep the rail in sync live so renaming a slide is immediately visible
    // under its thumbnail. Update just this thumb's label (cheap) rather than
    // rebuilding the whole rail on every keystroke.
    if (state.slideTitles) state.slideTitles[sl.id] = sl.title;
    const label = document.querySelector('#rail-list .thumb[data-id="' + (window.CSS && CSS.escape ? CSS.escape(sl.id) : sl.id) + '"] .thumb-label');
    if (label) { label.textContent = sl.title; label.title = sl.title; }
    markDirty();
  };
  const loopCb = $('i-loop-actions');
  if (loopCb) loopCb.onchange = () => {
    if (loopCb.checked) sl.loopActions = true; else delete sl.loopActions;
    markDirty();
  };
  const tplCb = $('i-template');
  if (tplCb) tplCb.onchange = () => {
    sl.template = tplCb.checked;
    if (tplCb.checked) state.slideTemplates[sl.id] = true; else delete state.slideTemplates[sl.id];
    markDirty();
    renderRail(); // reflect the template badge on the thumbnail
  };
  wireColorPicker('i-bg', val => {
    sl.background = sl.background || {};
    sl.background.color = val;
    markDirty(); renderCanvas();
  });
  wireColorPicker('i-outside', val => {
    if (val) sl.outsideColor = val; else delete sl.outsideColor;
    markDirty(); renderCanvas();
  });
  $('i-bgimg').oninput = () => {
    sl.background = sl.background || {};
    sl.background.image = stripAssetPrefix($('i-bgimg').value);
    markDirty(); renderCanvas();
  };
  $('i-bg-browse').onclick = async () => {
    const picked = await openAssetPicker({ mode: 'pick', accept: 'image' });
    if (picked) {
      sl.background = sl.background || {};
      sl.background.image = stripAssetPrefix(picked);
      $('i-bgimg').value = sl.background.image;
      commitDirty(); renderCanvas();
    }
  };
  $('i-customcss').oninput = () => {
    const v = $('i-customcss').value;
    if (v) sl.customCSS = v; else delete sl.customCSS;
    markDirty(); renderCanvas();
  };
  $('i-notes').oninput = () => {
    sl.notes = $('i-notes').value;
    markDirty();
    // Keep the bottom notes pane (if not being typed into) in step.
    const paneTa = $('notes-pane-text');
    if (paneTa && paneTa !== document.activeElement) paneTa.value = sl.notes;
  };

  $('i-tr-type').onchange = () => {
    const type = $('i-tr-type').value;
    if (!type) {
      // "Default (deck)" — drop the slide override so the deck-wide default applies.
      delete sl.transition;
    } else if (type === 'none') {
      // Explicit off for this slide regardless of the deck default.
      sl.transition = { type: 'none' };
    } else {
      sl.transition = sl.transition || {};
      sl.transition.type = type;
      if (!sl.transition.duration) sl.transition.duration = 400;
      if (!sl.transition.easing)   sl.transition.easing   = 'ease';
    }
    $('i-tr-extra').style.display = (type && type !== 'none') ? 'block' : 'none';
    markDirty();
  };
  $('i-tr-dur').oninput = () => {
    sl.transition = sl.transition || {};
    sl.transition.duration = parseInt($('i-tr-dur').value, 10) || 400;
    markDirty();
  };
  $('i-tr-ease').onchange = () => {
    sl.transition = sl.transition || {};
    sl.transition.easing = $('i-tr-ease').value;
    markDirty();
  };

}

// Wire the inputs inside the floating Deck panel. Called by renderDeckPanel
// every time the panel body is (re-)written. Mirrors the per-element
// inspector wiring style: each input writes through to state.deck and
// markDirty()s.
function wireDeckSettings() {
  const d = state.deck;
  if (!d) return;
  $('d-author').oninput = () => { d.author = $('d-author').value; markDirty(); };
  wireDeckVars(d);
  wireColorPicker('d-theme-bg', val => {
    d.theme = d.theme || {}; d.theme.background = val; markDirty();
  });
  wireColorPicker('d-theme-col', val => {
    d.theme = d.theme || {}; d.theme.color = val; markDirty();
  });
  wireColorPicker('d-theme-outside', val => {
    d.theme = d.theme || {};
    if (val) d.theme.outsideColor = val; else delete d.theme.outsideColor;
    markDirty();
  });
  $('d-theme-outside-customcss').oninput = () => {
    d.theme = d.theme || {};
    const v = $('d-theme-outside-customcss').value;
    if (v) d.theme.outsideCustomCSS = v; else delete d.theme.outsideCustomCSS;
    markDirty();
  };
  wireFontFamilyPicker('d-theme-ff', val => {
    d.theme = d.theme || {}; d.theme.fontFamily = val; markDirty(); renderCanvas();
  });
  wireFontSizeInput('d-theme-fs', v => {
    d.theme = d.theme || {};
    if (v) d.theme.fontSize = v; else delete d.theme.fontSize;
    markDirty(); renderCanvas();
  });
  wireFontFamilyPicker('d-theme-tff', val => {
    d.theme = d.theme || {};
    if (val) d.theme.terminalFontFamily = val; else delete d.theme.terminalFontFamily;
    markDirty(); renderCanvas();
  });
  wireFontSizeInput('d-theme-tfs', v => {
    d.theme = d.theme || {};
    if (v) d.theme.terminalFontSize = v; else delete d.theme.terminalFontSize;
    markDirty(); renderCanvas();
  });
  for (const [id, key] of [['d-theme-runlabel', 'runLabel'], ['d-theme-stoplabel', 'stopLabel']]) {
    $(id).oninput = () => {
      d.theme = d.theme || {};
      const v = $(id).value.trim();
      if (v) d.theme[key] = v; else delete d.theme[key];
      markDirty(); renderCanvas();
    };
  }
  $('d-theme-customcss').oninput = () => {
    d.theme = d.theme || {};
    const v = $('d-theme-customcss').value;
    if (v) d.theme.customCSS = v; else delete d.theme.customCSS;
    markDirty(); renderCanvas();
  };
  $('d-theme-code').onchange = () => {
    d.theme = d.theme || {}; d.theme.codeTheme = $('d-theme-code').value;
    const themeLink = document.getElementById('prism-theme-link');
    if (themeLink) {
      themeLink.href = '/static/prism/' + d.theme.codeTheme + '.min.css';
    }
    markDirty(); renderCanvas();
  };
  wireSelectArrows('d-theme-code', 'd-theme-code-prev', 'd-theme-code-next');
  for (const [id, key] of [['d-mermaid-theme', 'mermaidTheme'], ['d-mermaid-look', 'mermaidLook'], ['d-mermaid-layout', 'mermaidLayout']]) {
    $(id).onchange = () => {
      d.theme = d.theme || {};
      const v = $(id).value;
      if (v) d.theme[key] = v; else delete d.theme[key];
      markDirty(); renderCanvas();
    };
  }
  $('d-canvas-size').onchange = () => rescaleCanvasFromPicker(d);
  $('d-show-num').onchange = () => { d.showSlideNumbers = $('d-show-num').checked; markDirty(); };
  const syncUniqueSession = () => {
    const on = $('d-us-on').checked;
    const header = $('d-us-header').value.trim();
    if (!on && !header) delete d.uniqueSession;
    else d.uniqueSession = header ? { enabled: on, header } : { enabled: on };
    markDirty();
  };
  $('d-us-on').onchange = syncUniqueSession;
  $('d-us-header').oninput = syncUniqueSession;
  $('d-tc-persist').onchange = () => {
    // Preserve the existing id when toggling so flipping back on still
    // points at the same folder. Strip the wrapper entirely when the user
    // turns it on without a prior setting — the helper on the server
    // treats nil as "persistent: true" so we match that representation.
    const checked = $('d-tc-persist').checked;
    if (checked) {
      if (d.tempContext) d.tempContext.persistent = true;
      else delete d.tempContext;
    } else {
      d.tempContext = d.tempContext || {};
      d.tempContext.persistent = false;
    }
    markDirty();
  };
  $('d-tc-reset').onclick = async () => {
    const btn = $('d-tc-reset');
    const status = $('d-tc-status');
    if (!confirm('Wipe the shared tmp folder and allocate a new one? Any files left behind by previous terminal runs in named contexts will be deleted.')) return;
    btn.disabled = true;
    try {
      const resp = await af('/api/deck/temp-context/reset', { method: 'POST' });
      if (!resp.ok) {
        status.textContent = 'reset failed: ' + (await resp.text() || resp.status);
        return;
      }
      const j = await resp.json();
      if (j.id) {
        // Reflect the new id in-memory so re-rendering the panel shows it
        // without needing a deck refetch.
        d.tempContext = d.tempContext || { persistent: true };
        d.tempContext.id = j.id;
        status.textContent = 'current id: ' + j.id;
      } else {
        status.textContent = 'reset (ephemeral mode — next run picks a fresh folder)';
      }
    } catch (e) {
      status.textContent = 'reset failed: ' + e.message;
    } finally {
      btn.disabled = false;
    }
  };

  $('d-tr-type').onchange = () => {
    const type = $('d-tr-type').value;
    if (!type) {
      delete d.transition;
    } else {
      d.transition = d.transition || {};
      d.transition.type = type;
      if (!d.transition.duration) d.transition.duration = 400;
      if (!d.transition.easing)   d.transition.easing   = 'ease';
    }
    $('d-tr-extra').style.display = type ? 'block' : 'none';
    markDirty();
  };
  $('d-tr-dur').oninput = () => {
    d.transition = d.transition || {};
    d.transition.duration = parseInt($('d-tr-dur').value, 10) || 400;
    markDirty();
  };
  $('d-tr-ease').onchange = () => {
    d.transition = d.transition || {};
    d.transition.easing = $('d-tr-ease').value;
    markDirty();
  };
}

// Click-action picker: lets the author turn an element into a navigation
// control in the viewer (next/prev/menu/goto). Stored on el.clickAction.
// The "goto" kind exposes a slide picker; the chosen slide is stored by
// ID (stable across reordering) and the 1-based index is kept in sync as
// a fallback for old slide files that may resolve by index.
// Session variables are written one per line in the inspector.
//   ask fields:  "name = Label", with "name* = Label" for a required one
//   captures:    "name" (whole output) or "name = json.path"
const SESSION_VAR_NAME_RE = /^[A-Za-z0-9_.-]{1,64}$/;
function splitVarLine(line) {
  const i = line.indexOf('=');
  return i < 0 ? [line.trim(), ''] : [line.slice(0, i).trim(), line.slice(i + 1).trim()];
}
function parseAskFields(text) {
  return String(text || '').split('\n').map(splitVarLine).map(([k, label]) => {
    const required = k.endsWith('*');
    const name = required ? k.slice(0, -1).trim() : k;
    const f = { name };
    if (label) f.label = label;
    if (required) f.required = true;
    return f;
  }).filter(f => SESSION_VAR_NAME_RE.test(f.name));
}
function formatAskFields(fields) {
  return (fields || []).map(f => f.name + (f.required ? '*' : '') + (f.label ? ' = ' + f.label : '')).join('\n');
}
function parseCaptures(text) {
  return String(text || '').split('\n').map(splitVarLine)
    .filter(([k]) => SESSION_VAR_NAME_RE.test(k))
    .map(([k, path]) => (path ? { var: k, path } : { var: k }));
}
function formatCaptures(caps) {
  return (caps || []).map(c => c.var + (c.path ? ' = ' + c.path : '')).join('\n');
}

function clickActionEditorHTML(el) {
  const ca = el.clickAction || null;
  const kind = ca && ca.kind ? ca.kind : '';
  const opt = (v, label) =>
    `<option value="${v}" ${kind === v ? 'selected' : ''}>${label}</option>`;
  const slideIDs = state.slideIDs || [];
  const titles = state.slideTitles || {};
  // Build the goto-target dropdown from the deck's current slide list.
  const targetOpts = slideIDs.map((id, i) => {
    const sel = (ca && ca.kind === 'goto' && ca.slideId === id) ? 'selected' : '';
    const title = titles[id] || '';
    const label = `${i + 1}. ${title || id}`;
    return `<option value="${escAttr(id)}" ${sel}>${escHTML(label)}</option>`;
  }).join('');
  const showGoto = (kind === 'goto') ? '' : 'display:none;';
  const showAsk = (kind === 'ask') ? '' : 'display:none;';
  return `
    <select id="i-clickact-kind" style="width:100%">
      ${opt('',     '(none)')}
      ${opt('next', 'Next slide')}
      ${opt('prev', 'Previous slide')}
      ${opt('menu', 'Open slide menu')}
      ${opt('goto', 'Go to slide…')}
      ${opt('ask',  'Ask for session variables...')}
      ${opt('toggle', 'Switch a session variable on/off')}
    </select>
    <div id="i-clickact-cond-row" style="margin-top:6px;${kind ? '' : 'display:none;'}">
      <label style="font-size:11px;color:#888">Only when <input type="text" id="i-clickact-onlyif" value="${escAttr(ca && ca.onlyIf || '')}" placeholder="name=value" style="width:120px"></label>
      <label for="i-clickact-else" style="font-size:11px;color:#888">Otherwise, this action (JSON)</label>
      <textarea id="i-clickact-else" rows="2" style="width:100%" placeholder='{"kind":"goto","slideId":"other"}'>${escHTML(ca && ca.else ? JSON.stringify(ca.else) : '')}</textarea>
      <div class="empty-msg">The condition reads a deck value or <code>--var</code>: <code>name=value</code>, <code>name!=value</code> or <code>name</code>.</div>
    </div>
    <div id="i-clickact-toggle-row" style="margin-top:6px;${kind === 'toggle' ? '' : 'display:none;'}">
      <label style="font-size:11px;color:#888">Variable <input type="text" id="i-clickact-var" value="${escAttr(ca && ca.var || '')}" style="width:90px"></label>
      <label style="font-size:11px;color:#888">Value when on <input type="text" id="i-clickact-value" value="${escAttr(ca && ca.value || '')}" placeholder="on" style="width:90px"></label>
      <label><input type="checkbox" id="i-clickact-toggle-remember" ${ca && ca.remember ? 'checked' : ''}> Remember in the viewer's browser</label>
      <div class="empty-msg">A click switches <code>{{session.name|fallback}}</code> between the value and empty. Audio can autoplay while it is set.</div>
    </div>
    <div id="i-clickact-goto-row" style="margin-top:6px;${showGoto}">
      <label style="font-size:11px;color:#888">Target slide</label>
      <select id="i-clickact-target" style="width:100%">${targetOpts || '<option value="">(no slides)</option>'}</select>
    </div>
    <div id="i-clickact-ask-row" style="margin-top:6px;${showAsk}">
      <label for="i-clickact-fields" style="font-size:11px;color:#888">Fields, one per line: <code>name = Label</code> (<code>name*</code> = required)</label>
      <textarea id="i-clickact-fields" rows="3" style="width:100%" placeholder="username* = Your name">${escHTML(formatAskFields(ca && ca.fields))}</textarea>
      <label><input type="checkbox" id="i-clickact-remember" ${ca && ca.remember ? 'checked' : ''}> Remember in the viewer's browser</label>
      <div class="empty-msg">The viewer gets a small dialog. Use the answers as <code>{{session.name|fallback}}</code>.</div>
    </div>
  `;
}

// The element fields are split over tabs, like the deck settings. Every tab's
// fields stay in the DOM (hidden sections), so wireElementInspector is unchanged.
const EL_TABS = [
  ['content',   'Content'],
  ['layout',    'Layout'],
  ['style',     'Style'],
  ['behaviour', 'Actions'],
];
const EL_TAB_KEY = 'slides:editor:elTab';
function currentElTab() {
  let t = '';
  try { t = localStorage.getItem(EL_TAB_KEY) || ''; } catch {}
  return EL_TABS.some(([k]) => k === t) ? t : EL_TABS[0][0];
}
function wireElTabs(root) {
  root.querySelectorAll('[data-el-tab]').forEach(btn => {
    btn.onclick = () => {
      const k = btn.dataset.elTab;
      try { localStorage.setItem(EL_TAB_KEY, k); } catch {}
      root.querySelectorAll('[data-el-tab]').forEach(b => b.setAttribute('aria-selected', String(b === btn)));
      root.querySelectorAll('[data-el-sec]').forEach(sec => { sec.hidden = sec.dataset.elSec !== k; });
    };
  });
}
function elementInspectorHTML(el) {
  const tab = currentElTab();
  const sec = k => `<section class="el-tab-sec" data-el-sec="${k}" ${tab === k ? '' : 'hidden'}>`;
  const t = el.transform || {};
  const al = el.align || {};
  // Lines are 1-D: their geometry is the endpoints (edited in Content), so the
  // box Layout, lock-ratio, Transform, Align, and Padding sections don't apply.
  const line = isLine(el);
  return `
    <h3>${el.name ? escHTML(el.name) : cap(el.type) + ' element'} <span class="hdr-id" title="Element ID">${escHTML(el.id || '')}</span></h3>
    <div class="row"><div style="flex:1">
      <label>Name</label>
      <input type="text" id="i-el-name" value="${escAttr(el.name || '')}" placeholder="${escAttr(cap(el.type) + ' element')}" title="Author-facing label; shown in action lists. Not an identifier.">
    </div></div>
    <div class="el-tabs" role="tablist">
      ${EL_TABS.map(([k, label]) => `<button type="button" class="el-tab" role="tab" data-el-tab="${k}" aria-selected="${tab === k}">${label}</button>`).join('')}
    </div>
    ${sec('content')}
    ${contentEditorHTML(el)}
    </section>
    ${sec('layout')}
    ${line ? '' : `
    ${(window.Timeline && Timeline.editingMoment() && elementHasActions(state.currentSlide, el.id))
      ? '<div class="moment-note">Start position. To change where it is at the timeline moment, drag it on the slide.</div>' : ''}
    <div class="grid-2 grid-centered">
      <div><label>X</label>${numStepperHTML('i-x', el.position.x)}</div>
      <div><label>Y</label>${numStepperHTML('i-y', el.position.y)}</div>
      <div><label>W</label>${numStepperHTML('i-w', el.size.w, { min: 1 })}</div>
      <div><label>H</label>${numStepperHTML('i-h', el.size.h, { min: 1 })}</div>
    </div>
    <div style="margin-top:6px">
      <label><input type="checkbox" id="i-lock-ratio" ${el.lockRatio ? 'checked' : ''}> Lock w/h ratio (resize only)</label>
    </div>`}
    <div style="margin-top:6px">
      <label><input type="checkbox" id="i-lock-pos" ${el.lockPosition ? 'checked' : ''}> Lock position (drag/arrow keys)</label>
    </div>
    <div style="margin-top:6px">
      <label>Opacity (${Math.round((el.opacity !== undefined && el.opacity !== null ? el.opacity : 1) * 100)}%)</label>
      <input type="range" id="i-op" min="0" max="1" step="0.05" value="${el.opacity !== undefined && el.opacity !== null ? el.opacity : 1}" style="width:100%">
    </div>
    ${line ? '' : `
    <div class="grid-2 grid-centered" style="margin-top:6px">
      <div><label>Rotate°</label>${numStepperHTML('i-rot', t.rotate || 0)}</div>
      <div><label>Z</label>${numStepperHTML('i-z', el.z || 0)}</div>
    </div>
    <h3 style="margin-top:12px">Align</h3>
    <label>Horizontal</label>
    <div class="btn-group" id="i-h-grp">
      <button data-v="left" ${al.h === 'left' || !al.h ? 'class=active' : ''}>Left</button>
      <button data-v="center" ${al.h === 'center' ? 'class=active' : ''}>Center</button>
      <button data-v="right" ${al.h === 'right' ? 'class=active' : ''}>Right</button>
    </div>
    <label style="margin-top:6px">Vertical</label>
    <div class="btn-group" id="i-v-grp">
      <button data-v="top" ${al.v === 'top' || !al.v ? 'class=active' : ''}>Top</button>
      <button data-v="middle" ${al.v === 'middle' ? 'class=active' : ''}>Middle</button>
      <button data-v="bottom" ${al.v === 'bottom' ? 'class=active' : ''}>Bottom</button>
    </div>`}
    <h3 style="margin-top:12px">Order</h3>
    <div class="btn-group">
      <button id="i-front" title="Bring to Front">Front</button>
      <button id="i-fwd" title="Bring Forward">Forward</button>
      <button id="i-back" title="Send Backward">Backward</button>
      <button id="i-bottom" title="Send to Back">Back</button>
    </div>
    </section>
    ${sec('style')}
    ${line ? '' : `
    <h3 style="margin-top:6px">Transform</h3>
    <div class="grid-2 grid-centered">
      <div><label>Scale X</label>${numStepperHTML('i-sx', t.scale?.x || 1, { step: 0.1 })}</div>
      <div><label>Scale Y</label>${numStepperHTML('i-sy', t.scale?.y || 1, { step: 0.1 })}</div>
      <div><label>Skew X°</label>${numStepperHTML('i-skx', t.skew?.x || 0)}</div>
      <div><label>Skew Y°</label>${numStepperHTML('i-sky', t.skew?.y || 0)}</div>
    </div>
    <h3 style="margin-top:12px">Padding</h3>
    <div class="pad-cross">
      <div class="pad-cell pad-top">
        <label>Top</label>${numStepperHTML('i-pt', el.padding?.top || 0, { min: 0 })}
      </div>
      <div class="pad-cell pad-left">
        <label>Left</label>${numStepperHTML('i-pl', el.padding?.left || 0, { min: 0 })}
      </div>
      <div class="pad-cell pad-mid"></div>
      <div class="pad-cell pad-right">
        <label>Right</label>${numStepperHTML('i-pr', el.padding?.right || 0, { min: 0 })}
      </div>
      <div class="pad-cell pad-bottom">
        <label>Bottom</label>${numStepperHTML('i-pb', el.padding?.bottom || 0, { min: 0 })}
      </div>
    </div>
    <div style="margin-top:6px">
      <label><input type="checkbox" id="i-pad-link"> Link all sides</label>
    </div>`}
    <h3 style="margin-top:12px">Custom CSS</h3>
    <textarea id="i-css" rows="3" spellcheck="false"
      placeholder="border: 2px solid #f0f; box-shadow: 0 0 12px #000;"
      style="width:100%;box-sizing:border-box;font-family:ui-monospace,Menlo,monospace;font-size:12px;resize:vertical;">${escHTML(el.customCSS || '')}</textarea>
    </section>
    ${sec('behaviour')}
    <h3 style="margin-top:12px">Animation</h3>
    <button id="i-el-add-action" type="button"
      style="width:100%;padding:6px;border-radius:3px;cursor:pointer"
      title="Open the timeline: this element gets a row there; click in it to add an effect at that moment">✦ Animate in the timeline…</button>
    <h3 style="margin-top:12px">Click action</h3>
    ${clickActionEditorHTML(el)}
    </section>
    <div style="margin-top:12px"><button id="i-del" style="width:100%;background:#5a2a2a;border:1px solid #7a3a3a;color:#fff;padding:6px;border-radius:3px;cursor:pointer">Delete element</button></div>
  `;
}

// ─── Slide-level actions ─────────────────────────────────────────────────
//
// Actions live on the slide (sl.actions) rather than per-element. Each entry
// has a `target` field (element ID) plus the same trigger/duration/type/to
// payload that used to be on element.actions.
//
// The `init` trigger replaces the old el.initActions list: an action with
// trigger="init" applies its `to` block to the target's base state at slide
// load with no animation. The Go renderer collapses init entries into the
// element HTML before sending; the runtime never sees them.

// Lookup helper used by the inspector when an action references an element
// by ID. Walks slide elements, container children, and table container cells
// — same shape findElementAndOwner uses.
function findElementByIDInSlide(sl, id) {
  if (!id) return null;
  const r = findElementAndOwner.call(null, id);
  return r ? r.el : null;
}

const ACTION_TYPE_OPTIONS = [
  { value: 'fade-in', label: 'Fade in',  kind: 'canned' },
  { value: 'fade-out', label: 'Fade out', kind: 'canned' },
  { value: 'fly-in',  label: 'Fly in',   kind: 'canned' },
  { value: 'zoom-in', label: 'Zoom in',  kind: 'canned' },
  { value: 'wipe',    label: 'Wipe',     kind: 'canned' },
  { value: 'spin',    label: 'Spin',     kind: 'canned' },
  { value: 'wait',    label: 'Wait (pause)', kind: 'wait' },
  { value: 'move',    label: 'Move to',     kind: 'to' },
  { value: 'move-start', label: 'Move to start', kind: 'to' },
  { value: 'resize',  label: 'Resize to',   kind: 'to' },
  { value: 'rotate',  label: 'Rotate to',   kind: 'to' },
  { value: 'opacity', label: 'Opacity to',  kind: 'to' },
  { value: 'color',   label: 'Color to',    kind: 'to' },
  { value: 'bg',      label: 'Background to', kind: 'to' },
];

// Identify what kind of action a saved entry represents, to populate the
// Type dropdown. Property-delta actions are tagged by which `to` key they
// set; multi-key `to`s are not produced by the editor (only by hand-edits).
function actionTypeKey(a) {
  if (a.type === 'move-start') return 'move-start';
  if (a.to) {
    if (a.to.position)  return 'move';
    if (a.to.size)      return 'resize';
    if (a.to.transform) return 'rotate';
    if (typeof a.to.opacity === 'number') return 'opacity';
    if (a.to.color)      return 'color';
    if (a.to.background) return 'bg';
    return 'move'; // empty `to` — treat as move with no target
  }
  return a.type || 'fade-in';
}

// Best-effort label for a target option in the dropdown. Combines the
// element's type and a short summary of its primary content / id so the
// author can pick the right one without memorising IDs.
function targetSummary(el) {
  if (!el) return '';
  // An author-given name wins — it's the whole point of naming an element.
  if (el.name && el.name.trim()) return el.name.trim();
  const t = el.type || '';
  const c = el.content || {};
  let snippet = '';
  if (t === 'text' && c.markdown) {
    snippet = String(c.markdown).split('\n')[0].slice(0, 24);
  } else if ((t === 'image' || t === 'gif' || t === 'video' || t === 'take') && c.src) {
    snippet = String(c.src).split('/').pop().slice(0, 24);
  } else if (t === 'code' && c.name) {
    snippet = String(c.name).slice(0, 24);
  } else if (t === 'shape' && c.shape) {
    snippet = c.shape;
  } else if (t === 'terminal' && c.command) {
    snippet = String(c.command).slice(0, 24);
  } else if (t === 'url' && c.text) {
    snippet = String(c.text).slice(0, 24);
  } else if (t === 'input' && c.var) {
    snippet = String(c.var).slice(0, 24);
  }
  const id = (el.id || '').slice(0, 6);
  return snippet ? `${t}: ${snippet} [${id}]` : `${t} [${id}]`;
}

// Flat list of every element on the slide reachable as an action target.
// Walks slide.elements + container children + table container-cell children.
function targetableElements(sl) {
  const out = [];
  function walk(el) {
    if (!el) return;
    out.push(el);
    if (el.type === 'container') {
      const kids = (el.content && el.content.children) || [];
      for (const k of kids) walk(k);
    } else if (el.type === 'table') {
      const rows = (el.content && el.content.rows) || [];
      for (const row of rows) {
        const cells = (row && row.cells) || [];
        for (const cell of cells) {
          if (cell && cell.mode === 'container' && Array.isArray(cell.elements)) {
            for (const k of cell.elements) walk(k);
          }
        }
      }
    }
  }
  if (sl && Array.isArray(sl.elements)) {
    for (const el of sl.elements) walk(el);
  }
  return out;
}

function ensureSlideActionsArray(sl) {
  if (!Array.isArray(sl.actions)) sl.actions = [];
  return sl.actions;
}

// Resolve the element a slide action targets. Returns null if the target
// ID no longer matches any element on the slide.
function resolveActionTarget(sl, a) {
  if (!a || !a.target) return null;
  return targetableElements(sl).find(e => e.id === a.target) || null;
}

function contentEditorHTML(el) {
  const c = el.content || {};
  switch (el.type) {
    case 'text': return `
      <label style="display:flex; justify-content:space-between; align-items:center;">
        Text
        <label style="font-weight:normal; display:flex; align-items:center; gap:4px; margin:0;">
          <input type="checkbox" id="c-plain" ${c.isPlaintext ? 'checked' : ''} style="margin:0;">
          Plaintext
        </label>
      </label>
      <div style="margin-top:4px"><label title="Fill {{deck.name}} from the deck variables, and {{user.name}}, {{user.field.x}}, {{header.X-Foo}}, {{session.x}} (fallback: {{user.name|guest}}) from the session of whoever views or runs it. Off: braces are shown as written (e.g. Go templates)."><input type="checkbox" id="c-ph" ${c.placeholders ? 'checked' : ''}> Session placeholders <code>{{user.name}}</code></label></div>
      <textarea id="c-md" style="margin-top:4px;overflow:hidden;resize:none;">${escHTML(c.markdown || '')}</textarea>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label>${fontSizeInputHTML('c-fs', c.fontSize, 'e.g. 64px')}</div>
        <div><label>Color</label>${colorPickerHTML('c-col', c.color || '#222222')}</div>
      </div>
      <div style="margin-top:6px">
        <label>Font family</label>
        ${fontFamilyPickerHTML('c-ff', c.fontFamily)}
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Style</label>
          <div class="btn-group">
            <button id="c-b" ${c.bold ? 'class=active' : ''}>B</button>
            <button id="c-i" ${c.italic ? 'class=active' : ''}>I</button>
          </div>
        </div>
      </div>
    `;
    case 'image': return `
      <label>Source URL or asset path</label>
      <div class="inline-pick">
        <input type="text" id="c-src" value="${escAttr(c.src || '')}">
        <button id="c-browse" type="button" title="Pick from assets/">Browse…</button>
      </div>
      <div style="margin-top:6px">
        <label>Upload new</label>
        <input type="file" id="c-upload" accept="image/*">
      </div>
      <label style="margin-top:6px">Fit</label>
      <div class="btn-group">
        <button id="c-fit-contain" ${(!c.fit || c.fit === 'contain') ? 'class=active' : ''}>Contain</button>
        <button id="c-fit-cover" ${c.fit === 'cover' ? 'class=active' : ''}>Cover</button>
      </div>
      <label style="margin-top:6px">Shape</label>
      <div class="btn-group">
        <button id="c-shape-rect"    ${(!c.shape || c.shape === 'rect') ? 'class=active' : ''}>Rectangle</button>
        <button id="c-shape-ellipse" ${c.shape === 'ellipse' ? 'class=active' : ''}>Ellipse / Circle</button>
      </div>
    `;
    case 'gif': return `
      <label>Source URL or asset path (animated gif/png/webp)</label>
      <div class="inline-pick">
        <input type="text" id="c-src" value="${escAttr(c.src || '')}">
        <button id="c-browse" type="button" title="Pick from assets/">Browse…</button>
      </div>
      <div style="margin-top:6px">
        <label>Upload new</label>
        <input type="file" id="c-upload" accept="image/gif,image/png,image/webp,image/*">
      </div>
      <label style="margin-top:6px">Fit</label>
      <div class="btn-group">
        <button id="c-fit-contain" ${(!c.fit || c.fit === 'contain') ? 'class=active' : ''}>Contain</button>
        <button id="c-fit-cover" ${c.fit === 'cover' ? 'class=active' : ''}>Cover</button>
      </div>
      <label style="margin-top:6px">Shape</label>
      <div class="btn-group">
        <button id="c-shape-rect"    ${(!c.shape || c.shape === 'rect') ? 'class=active' : ''}>Rectangle</button>
        <button id="c-shape-ellipse" ${c.shape === 'ellipse' ? 'class=active' : ''}>Ellipse / Circle</button>
      </div>
    `;
    case 'video': return `
      <label>Source URL or asset path</label>
      <div class="inline-pick">
        <input type="text" id="c-src" value="${escAttr(c.src || '')}">
        <button id="c-browse" type="button" title="Pick from assets/">Browse…</button>
      </div>
      <div style="margin-top:6px">
        <label>Upload new</label>
        <input type="file" id="c-upload" accept="video/*">
      </div>
      <label style="margin-top:6px">Poster (optional)</label>
      <div class="inline-pick">
        <input type="text" id="c-poster" value="${escAttr(c.poster || '')}">
        <button id="c-poster-browse" type="button" title="Pick from assets/">Browse…</button>
      </div>
      <label style="margin-top:6px">Fit</label>
      <div class="btn-group">
        <button id="c-fit-contain" ${(!c.fit || c.fit === 'contain') ? 'class=active' : ''}>Contain</button>
        <button id="c-fit-cover" ${c.fit === 'cover' ? 'class=active' : ''}>Cover</button>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-controls" ${c.controls ? 'checked' : ''}> Controls</label>
        <label><input type="checkbox" id="c-autoplay" ${c.autoplay ? 'checked' : ''}> Autoplay</label>
        <label><input type="checkbox" id="c-loop" ${c.loop ? 'checked' : ''}> Loop</label>
        <label><input type="checkbox" id="c-muted" ${c.muted ? 'checked' : ''}> Muted</label>
      </div>
      <div id="c-autoplay-delay-row" style="margin-top:6px;${c.autoplay ? '' : 'display:none;'}">
        <label>Autoplay delay (ms) <input type="number" id="c-autoplay-delay" min="0" step="50" value="${c.autoplayDelay != null ? c.autoplayDelay : 500}" style="width:80px"></label>
      </div>
    `;
    case 'take': return `
      <label>Recording asset (.take or asciicast .cast)</label>
      <div class="inline-pick">
        <input type="text" id="c-src" value="${escAttr(c.src || '')}">
        <button id="c-browse" type="button" title="Pick from assets/">Browse…</button>
      </div>
      <div style="margin-top:6px">
        <label>Upload new</label>
        <input type="file" id="c-upload" accept=".take,.cast">
      </div>
      ${takeTimeRow('c-start-at', 'Start at', c.startAt, '0',
        'Where playback starts: seconds (12.5), minutes:seconds (0:14.8) or a marker of the recording')}
      ${takeTimeRow('c-stop-at', 'Stop at', c.stopAt, 'end',
        'Where playback pauses: seconds, minutes:seconds or a marker; play again to continue past it')}
      ${takeTimeRow('c-poster', 'Poster at', c.poster, c.stopAt || 'end',
        'Frame shown before playing, in the editor and in print/PDF: seconds, minutes:seconds or a marker. Empty = the stop point, else the end')}
      <div id="c-take-markers-hint" class="empty-msg" style="margin-top:4px"></div>
      <div style="margin-top:6px">
        <button id="c-take-fit" type="button" ${c.src ? '' : 'disabled'}
          title="Keep the width and set the height so the player fits the recording's terminal with no empty bands (the control bar counts)">Fit height to recording</button>
        <span id="c-take-fit-msg" class="empty-msg"></span>
      </div>
      <div style="margin-top:6px">
        <label>Speed <input type="number" id="c-speed" min="0.25" max="16" step="0.25" value="${c.speed || 1}" style="width:70px"></label>
        <label title="Cap pauses to this many seconds; 0 = the recording's own limit">Max pause (s) <input type="number" id="c-idle" min="0" step="0.5" value="${c.idleTimeLimit || 0}" style="width:70px"></label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-controls" ${c.hideControls ? '' : 'checked'}> Controls</label>
        <label><input type="checkbox" id="c-autoplay" ${c.autoplay ? 'checked' : ''}> Autoplay</label>
        <label><input type="checkbox" id="c-loop" ${c.loop ? 'checked' : ''}> Loop</label>
      </div>
      <div id="c-autoplay-delay-row" style="margin-top:6px;${c.autoplay ? '' : 'display:none;'}">
        <label>Autoplay delay (ms) <input type="number" id="c-autoplay-delay" min="0" step="50" value="${c.autoplayDelay != null ? c.autoplayDelay : 500}" style="width:80px"></label>
      </div>
    `;
    case 'audio': return `
      <label>Source URL or asset path</label>
      <div class="inline-pick">
        <input type="text" id="c-src" value="${escAttr(c.src || '')}">
        <button id="c-browse" type="button" title="Pick from assets/">Browse…</button>
      </div>
      <div style="margin-top:6px">
        <label>Upload new</label>
        <input type="file" id="c-upload" accept="audio/*">
      </div>
      <div style="margin-top:6px">
        <label>Display
          <select id="c-display" style="margin-left:6px">
            <option value="bar"      ${audioDisplayMode(c) === 'bar'       ? 'selected' : ''}>Full bar</option>
            <option value="button"   ${audioDisplayMode(c) === 'button'    ? 'selected' : ''}>Play/pause button</option>
            <option value="icon"     ${audioDisplayMode(c) === 'icon'      ? 'selected' : ''}>Speaker icon</option>
            <option value="invisible"${audioDisplayMode(c) === 'invisible' ? 'selected' : ''}>Invisible</option>
          </select>
        </label>
      </div>
      <div id="c-controls-row" style="margin-top:6px;${audioDisplayMode(c) === 'bar' ? '' : 'display:none;'}">
        <label><input type="checkbox" id="c-controls" ${c.controls !== false ? 'checked' : ''}> Controls</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-autoplay" ${c.autoplay ? 'checked' : ''}> Autoplay</label>
        <label><input type="checkbox" id="c-loop" ${c.loop ? 'checked' : ''}> Loop</label>
        <label><input type="checkbox" id="c-muted" ${c.muted ? 'checked' : ''}> Muted</label>
        <label title="Start at the beginning on every visit of the slide, not where it was left"><input type="checkbox" id="c-restart" ${c.restart ? 'checked' : ''}> Restart on return</label>
      </div>
      <div style="margin-top:6px">
        <label title="Plays on slide enter while the viewer's {{session.name}} is set, e.g. by a 'Switch a session variable' click action">Autoplay while session variable <input type="text" id="c-autoplay-var" value="${escAttr(c.autoplayVar || '')}" style="width:90px"></label>
      </div>
      <div id="c-autoplay-delay-row" style="margin-top:6px;${c.autoplay ? '' : 'display:none;'}">
        <label>Autoplay delay (ms) <input type="number" id="c-autoplay-delay" min="0" step="50" value="${c.autoplayDelay != null ? c.autoplayDelay : 500}" style="width:80px"></label>
      </div>
    `;
    case 'tts': return `
      <label>Text to speak</label>
      <textarea id="c-text" rows="4" style="width:100%;resize:vertical">${escAttr(c.text || '')}</textarea>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Voice</label>
          <select id="c-voice" style="width:100%"><option value="">(default)</option></select>
        </div>
        <div><label>Lang (BCP-47)</label><input type="text" id="c-lang" value="${escAttr(c.lang || '')}" placeholder="en-US"></div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Rate (0.1–10)</label><input type="number" id="c-rate"   min="0.1" max="10" step="0.1" value="${c.rate   || 1}"></div>
        <div><label>Pitch (0–2)</label>  <input type="number" id="c-pitch"  min="0"   max="2"  step="0.1" value="${c.pitch  || 1}"></div>
        <div><label>Volume (0–1)</label> <input type="number" id="c-volume" min="0"   max="1"  step="0.1" value="${c.volume || 1}"></div>
      </div>
      <div style="margin-top:6px">
        <label>Display
          <select id="c-display" style="margin-left:6px">
            <option value="button"    ${ttsDisplayMode(c) === 'button'    ? 'selected' : ''}>Play button</option>
            <option value="icon"      ${ttsDisplayMode(c) === 'icon'      ? 'selected' : ''}>Speech-bubble icon</option>
            <option value="invisible" ${ttsDisplayMode(c) === 'invisible' ? 'selected' : ''}>Invisible</option>
          </select>
        </label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-autoplay" ${c.autoplay ? 'checked' : ''}> Autoplay</label>
        <label><input type="checkbox" id="c-loop"     ${c.loop     ? 'checked' : ''}> Loop</label>
      </div>
      <div id="c-autoplay-delay-row" style="margin-top:6px;${c.autoplay ? '' : 'display:none;'}">
        <label>Autoplay delay (ms) <input type="number" id="c-autoplay-delay" min="0" step="50" value="${c.autoplayDelay != null ? c.autoplayDelay : 500}" style="width:80px"></label>
      </div>
      <div style="margin-top:6px">
        <button type="button" id="c-tts-preview">▶ Preview</button>
        <button type="button" id="c-tts-stop">■ Stop</button>
      </div>
    `;
    case 'shape': {
      const cur = c.shape || 'rect';
      const opts = SHAPE_TYPES.map(([v, l]) =>
        `<option value="${v}" ${cur === v ? 'selected' : ''}>${l}</option>`).join('');
      // Lines are 1-D: stroke + two endpoints + optional arrowheads. No fill,
      // radius, or image (no interior area).
      if (cur === 'line') {
        const f = c.from || { x: 0, y: 0 }, t = c.to || { x: 0, y: 0 };
        return `
        <label>Shape</label>
        <select id="c-shape-sel">${opts}</select>
        <div class="grid-2" style="margin-top:6px">
          <div><label>Stroke</label>${colorPickerHTML('c-stroke', c.stroke || '#3366ff')}</div>
          <div><label>Stroke W</label>${numStepperHTML('c-sw', c.strokeWidth || 6, { min: 1 })}</div>
        </div>
        <h3 style="margin-top:12px">Endpoints</h3>
        <div class="grid-2 grid-centered">
          <div><label>From X</label>${numStepperHTML('c-x1', Math.round(f.x))}</div>
          <div><label>From Y</label>${numStepperHTML('c-y1', Math.round(f.y))}</div>
          <div><label>To X</label>${numStepperHTML('c-x2', Math.round(t.x))}</div>
          <div><label>To Y</label>${numStepperHTML('c-y2', Math.round(t.y))}</div>
        </div>
        <div class="grid-2" style="margin-top:6px">
          <div><label><input type="checkbox" id="c-arrow-start" ${c.startArrow ? 'checked' : ''}> Start arrow</label></div>
          <div><label><input type="checkbox" id="c-arrow-end" ${c.endArrow ? 'checked' : ''}> End arrow</label></div>
        </div>
        <p class="muted" style="font-size:12px;margin-top:6px">Drag an endpoint onto a shape to attach it; the line then follows that shape.</p>
        `;
      }
      const hasImg = !!c.image;
      return `
        <label>Shape</label>
        <select id="c-shape-sel">${opts}</select>
        <div class="grid-2" style="margin-top:6px">
          <div><label>Fill</label>${colorPickerHTML('c-fill', c.fill || '#cccccc')}</div>
          <div><label>Stroke</label>${colorPickerHTML('c-stroke', c.stroke || '#000000')}</div>
          <div><label>Stroke W</label><input type="number" id="c-sw" value="${c.strokeWidth || 0}"></div>
          <div><label>Radius</label><input type="number" id="c-rad" value="${c.radius || 0}"></div>
        </div>
        <label style="margin-top:6px">Image fill (clipped to shape; overrides Fill color)</label>
        <div class="inline-pick">
          <input type="text" id="c-img" value="${escAttr(c.image || '')}" placeholder="asset path or URL">
          <button id="c-img-browse" type="button" title="Pick from assets/">Browse…</button>
          <button id="c-img-clear" type="button" title="Remove image fill" ${hasImg ? '' : 'disabled'}>×</button>
        </div>
        <div style="margin-top:4px">
          <label>Upload new</label>
          <input type="file" id="c-img-upload" accept="image/*">
        </div>
        <div style="margin-top:6px;display:${hasImg ? 'block' : 'none'}" id="c-img-fit-row">
          <label>Image fit</label>
          <div class="btn-group">
            <button id="c-img-fit-cover"   ${(!c.imageFit || c.imageFit === 'cover')  ? 'class=active' : ''}>Cover</button>
            <button id="c-img-fit-contain" ${c.imageFit === 'contain' ? 'class=active' : ''}>Contain</button>
          </div>
        </div>
      `;
    }
    case 'code': return `
      <div class="grid-2" style="margin-top:6px">
        <div><label>Language</label><input type="text" id="c-lang" value="${escAttr(c.language || '')}"></div>
        <div><label>Background</label>${colorPickerHTML('c-bg', c.background || '', 'Default (Theme)', 'code-bg-options')}</div>
      </div>
      <div class="row" style="margin-top:6px"><div style="flex:1">
        <label>Code theme (this element)</label>
        <div class="theme-picker-row">
          <button type="button" id="c-theme-prev" class="theme-arrow" title="Previous theme">‹</button>
          <select id="c-theme">
            ${codeThemeOptionsHTML(c.theme, true)}
          </select>
          <button type="button" id="c-theme-next" class="theme-arrow" title="Next theme">›</button>
        </div>
      </div></div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label>${fontSizeInputHTML('c-fs', c.fontSize, '64px')}</div>
        <div style="grid-column: 1 / -1"><label>Font family</label>${fontFamilyPickerHTML('c-ff', c.fontFamily, FONT_PICKER_DEFAULT_MONO)}</div>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-edit" ${c.editable ? 'checked' : ''}> Editable in viewer</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-copy" ${c.copy ? 'checked' : ''}> Copy button (copy code to clipboard)</label>
      </div>
      <div style="margin-top:6px"><label title="Fill {{deck.name}} from the deck variables, and {{user.name}}, {{user.field.x}}, {{header.X-Foo}}, {{session.x}} (fallback: {{user.name|guest}}) from the session of whoever views or runs it. Off: braces are shown as written (e.g. Go templates)."><input type="checkbox" id="c-ph" ${c.placeholders ? 'checked' : ''}> Session placeholders <code>{{user.name}}</code> (a Run that splices this code uses your values)</label></div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-scroll-end" ${c.scrollToEnd ? 'checked' : ''}> Scroll to end on load (show last lines)</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-hide-scroll-y" ${c.hideScrollbarY ? 'checked' : ''}> Hide vertical scrollbar</label>
        <label style="margin-left:12px"><input type="checkbox" id="c-hide-scroll-x" ${c.hideScrollbarX ? 'checked' : ''}> Hide horizontal scrollbar</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-dyn" ${c.dynamic ? 'checked' : ''}> Dynamic source (load from file)</label>
      </div>
      <div id="c-dyn-opts" style="display:${c.dynamic ? 'block' : 'none'}; padding: 8px; background: #333; margin-top:4px; border-radius: 4px;">
        <label>Source from terminal (reads from that terminal's /tmp dir)</label>
        ${terminalElementPickerHTML('c-from-term-id', c.fromTerminalId || '')}
        <label style="margin-top:6px">Source from shared context (overrides the picker above; reads from the named tmp context any terminal populated)</label>
        <input type="text" id="c-from-context" value="${escAttr(c.fromContext || '')}" placeholder="e.g. demo  —  letters/digits/._- only">
        <label style="margin-top:6px">File path${(c.fromTerminalId || c.fromContext) ? ' (relative to tmp dir / context dir)' : ''}</label>
        <div class="inline-pick">
          <input type="text" id="c-file" value="${escAttr(c.file || '')}" placeholder="e.g. main.go">
          <button id="c-file-browse" type="button" title="${(c.fromTerminalId || c.fromContext) ? 'Browse the tmp / context dir' : 'Pick from assets/'}">Browse…</button>
        </div>
        <div class="grid-2" style="margin-top:4px">
          <div><label>Start line</label><input type="number" id="c-start" value="${c.startLine || 1}" min="1"></div>
          <div><label>Lines to take</label><input type="number" id="c-lines" value="${c.lines || 0}" placeholder="0 = all"></div>
        </div>
      </div>
      <div id="c-src-opt" style="display:${c.dynamic ? 'none' : 'block'}; margin-top:6px">
        <label>Source</label>
        <textarea id="c-src" style="min-height:120px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escHTML(c.source || '')}</textarea>
        <label style="margin-top:6px">Save to file (writes Source to this path)</label>
        <div class="inline-pick">
          <input type="text" id="c-savefile" value="${escAttr(c.saveFile || '')}" placeholder="e.g. main.go">
          <button id="c-save-go" type="button" title="Write source to file">Save</button>
        </div>
        <div id="c-save-status" style="margin-top:4px;font-size:12px;color:#8a8;"></div>
      </div>
    `;
    case 'embed': return `
      <label>HTML (sandboxed)</label>
      <textarea id="c-html" style="min-height:120px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escHTML(c.html || '')}</textarea>
    `;
    case 'iframe': return `
      <label>URL</label>
      <input type="text" id="c-url" value="${escAttr(c.url || '')}" placeholder="https://www.example.com/">
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Render as</label>
          <select id="c-renderas">
            <option value="iframe" ${(!c.renderAs || c.renderAs === 'iframe') ? 'selected' : ''}>&lt;iframe&gt;</option>
            <option value="object" ${c.renderAs === 'object' ? 'selected' : ''}>&lt;object&gt;</option>
            <option value="embed"  ${c.renderAs === 'embed'  ? 'selected' : ''}>&lt;embed&gt;</option>
          </select>
        </div>
        <div>
          <label>MIME type (object/embed)</label>
          <input type="text" id="c-iframetype" value="${escAttr(c.type || '')}" placeholder="application/pdf">
        </div>
      </div>
      <label style="margin-top:6px">Sandbox (iframe only, blank = default, "none" = unsandboxed)</label>
      <input type="text" id="c-sandbox" value="${escAttr(c.sandbox || '')}" placeholder="allow-scripts allow-same-origin allow-forms allow-popups allow-presentation">
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label><input type="checkbox" id="c-allowfs" ${c.allowFullscreen ? 'checked' : ''}> Allow fullscreen</label>
        </div>
        <div>
          <label>Referrer policy</label>
          <select id="c-refpol">
            <option value=""               ${!c.referrerPolicy ? 'selected' : ''}>(browser default)</option>
            <option value="no-referrer"    ${c.referrerPolicy === 'no-referrer' ? 'selected' : ''}>no-referrer</option>
            <option value="origin"         ${c.referrerPolicy === 'origin' ? 'selected' : ''}>origin</option>
            <option value="same-origin"    ${c.referrerPolicy === 'same-origin' ? 'selected' : ''}>same-origin</option>
            <option value="strict-origin"  ${c.referrerPolicy === 'strict-origin' ? 'selected' : ''}>strict-origin</option>
          </select>
        </div>
      </div>
      <div class="empty-msg">URL is loaded directly from the deck. External http: URLs are blocked by CSP; use https.</div>
    `;
    case 'qrcode': return `
      <label>Text / URL to encode</label>
      <textarea id="c-text" style="min-height:80px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escHTML(c.text || '')}</textarea>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Error correction</label>
          <select id="c-ec">
            <option value="L" ${c.errorCorrection === 'L' ? 'selected' : ''}>L (~7%)</option>
            <option value="M" ${(!c.errorCorrection || c.errorCorrection === 'M') ? 'selected' : ''}>M (~15%)</option>
            <option value="Q" ${c.errorCorrection === 'Q' ? 'selected' : ''}>Q (~25%)</option>
            <option value="H" ${c.errorCorrection === 'H' ? 'selected' : ''}>H (~30%)</option>
          </select>
        </div>
        <div><label>Margin (modules)</label><input type="number" id="c-margin" value="${Number.isFinite(c.margin) ? c.margin : 4}" min="0"></div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Background</label>${colorPickerHTML('c-bg', c.background || '#ffffff')}</div>
        <div><label>Foreground</label>${colorPickerHTML('c-fg', c.foreground || '#000000')}</div>
      </div>
    `;
    case 'math': return `
      <label>LaTeX</label>
      <textarea id="c-latex" style="min-height:120px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escHTML(c.latex || '')}</textarea>
      <label style="margin-top:6px"><input type="checkbox" id="c-display" ${c.displayMode ? 'checked' : ''}> Display mode (block style)</label>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label>${fontSizeInputHTML('c-fs', c.fontSize, '(default 64px)')}</div>
        <div><label>Color</label>${colorPickerHTML('c-col', c.color || '', '(inherits)', '', mathEffectiveColor())}</div>
      </div>
      <div style="margin-top:6px">
        <label>Background</label>${colorPickerHTML('c-bg', c.background || '', 'transparent', '', mathEffectiveBackground())}
      </div>
      <div style="margin-top:6px;font-size:12px;color:#888">
        Font family / bold / italic come from LaTeX (e.g. <code>\\mathbf{x}</code>) so KaTeX glyphs stay correct. Alignment lives in the Align panel below.
      </div>
      <div style="margin-top:6px;font-size:12px;color:#888">
        Examples: <code>E = mc^2</code>, <code>\\sum_{i=1}^{n} i</code>, <code>\\frac{a}{b}</code>, <code>\\int_0^\\pi \\sin x \\, dx</code>.
      </div>
    `;
    case 'mermaid': return `
      <label>Mermaid source</label>
      <textarea id="c-src" style="min-height:200px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escHTML(c.source || '')}</textarea>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Theme</label>
          <select id="c-theme">${mermaidOptionsHTML(MERMAID_THEMES, c.theme, 'Deck default')}</select>
        </div>
        <div><label>Background</label>${colorPickerHTML('c-bg', c.background || '', 'e.g. #ffffff or transparent')}</div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Look</label>
          <select id="c-look">${mermaidOptionsHTML(MERMAID_LOOKS, c.look, 'Deck default')}</select>
        </div>
        <div>
          <label>Layout</label>
          <select id="c-layout">${mermaidOptionsHTML(MERMAID_LAYOUTS, c.layout, 'Deck default')}</select>
        </div>
      </div>
      <div style="margin-top:6px;font-size:12px;color:#888">
        Layout applies to flowchart, class, state, ER and similar graph diagrams. A <code>---</code> config block in the source overrides these.
      </div>
      <div style="margin-top:6px;font-size:12px;color:#888">
        Examples: <code>flowchart LR; A--&gt;B</code>, <code>sequenceDiagram</code>, <code>classDiagram</code>, <code>gantt</code>.
      </div>
    `;
    case 'url': return `
      <label>URL / Link Address</label>
      <input type="text" id="c-url" value="${escAttr(c.url || '')}" placeholder="https://...">
      <label style="margin-top:6px">Link Text (markdown)</label>
      <input type="text" id="c-text" value="${escAttr(c.text || '')}">
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label>${fontSizeInputHTML('c-fs', c.fontSize, 'e.g. 64px')}</div>
        <div><label>Color</label>${colorPickerHTML('c-col', c.color || '#222222')}</div>
      </div>
      <div style="margin-top:6px">
        <label>Font family</label>
        ${fontFamilyPickerHTML('c-ff', c.fontFamily)}
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Style</label>
          <div class="btn-group">
            <button id="c-b" ${c.bold ? 'class=active' : ''}>B</button>
            <button id="c-i" ${c.italic ? 'class=active' : ''}>I</button>
          </div>
        </div>
      </div>
    `;
    case 'input': return `
      <label>Session variable</label>
      <input type="text" id="c-var" value="${escAttr(c.var || '')}" placeholder="name">
      <div style="margin-top:4px;font-size:12px;color:#888">
        Use it as <code>{{session.${escHTML(c.var || 'name')}}}</code> in text, code and terminals with placeholders on.
      </div>
      <label style="margin-top:6px">Initial value</label>
      <input type="text" id="c-value" value="${escAttr(c.value || '')}">
      <label style="margin-top:6px">Placeholder</label>
      <input type="text" id="c-ph" value="${escAttr(c.placeholder || '')}">
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-remember" ${c.remember ? 'checked' : ''}> Remember across browser restarts</label>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label>${fontSizeInputHTML('c-fs', c.fontSize, 'e.g. 32px')}</div>
        <div><label>Color</label>${colorPickerHTML('c-col', c.color || '#222222')}</div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Background</label>${colorPickerHTML('c-bg', c.background || '#ffffff')}</div>
      </div>
    `;
    case 'terminal': return `
      <label>Command (runs via <code>sh -c</code> on the server)</label>
      <textarea id="c-cmd" style="min-height:80px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace" ${c.commandFromCodeId ? 'disabled' : ''}>${escHTML(c.command || '')}</textarea>
      <label style="margin-top:6px">Read command from code element (live; ignores the textarea above when set)</label>
      ${codeElementPickerHTML('c-cmdfrom-id', c.commandFromCodeId || '')}
      <label style="margin-top:4px;${c.commandFromCodeId ? '' : 'display:none'}"><input type="checkbox" id="c-runoncode" ${c.runButtonOnCode ? 'checked' : ''}> Show the Run button on that code element</label>
      <label style="margin-top:6px">Prepare (runs before the command in the same setup — output is not shown)</label>
      <textarea id="c-prepare" style="min-height:50px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace" placeholder="e.g. git clone … . ; npm ci">${escHTML(c.prepare || '')}</textarea>
      <label style="margin-top:6px">Cleanup (runs after the command in the same setup, even on failure — output is not shown)</label>
      <textarea id="c-cleanup" style="min-height:50px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace" placeholder="e.g. rm -rf node_modules">${escHTML(c.cleanup || '')}</textarea>
      <div style="margin-top:6px"><label>Working dir (relative to deck)</label><input type="text" id="c-cwd" value="${escAttr(c.cwd || '')}" placeholder="."></div>
      <div style="margin-top:6px"><label>Prompt</label><input type="text" id="c-prompt" value="${escAttr(c.prompt || '$ ')}"></div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-auto" ${c.autoRun ? 'checked' : ''}> Auto-run on viewer</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-hide-run" ${c.hideRunButton ? 'checked' : ''}> Hide Run button (for a terminal that runs by itself)</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-hide" ${c.hideCommand ? 'checked' : ''}> Hide command (show output only)</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-show-exit" ${c.showExitCode ? 'checked' : ''}> Show exit code</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-hide-scroll-y" ${c.hideScrollbarY ? 'checked' : ''}> Hide vertical scrollbar</label>
        <label style="margin-left:12px"><input type="checkbox" id="c-hide-scroll-x" ${c.hideScrollbarX ? 'checked' : ''}> Hide horizontal scrollbar</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-usetmp" ${c.useTmp ? 'checked' : ''}> Run in fresh <code>/tmp/slides-&lt;id&gt;</code> (cwd is relative to it)</label>
      </div>
      <div style="margin-top:6px"><label title="Fill {{deck.name}} from the deck variables, and {{user.name}}, {{user.field.x}}, {{header.X-Foo}}, {{session.x}} (fallback: {{user.name|guest}}) from the session of whoever views or runs it. Off: braces are shown as written (e.g. Go templates)."><input type="checkbox" id="c-ph" ${c.placeholders ? 'checked' : ''}> Session placeholders <code>{{user.name}}</code> in command (output stays private)</label></div>
      <div style="margin-top:6px">
        <label for="c-capture">Save the result as session variables, one per line: <code>name</code> (whole output) or <code>name = json.path</code></label>
        <textarea id="c-capture" rows="2" style="width:100%" placeholder="pod_ip = status.podIP">${escHTML(formatCaptures(c.capture))}</textarea>
      </div>
      <div style="margin-top:6px">
        <label>Shared context (optional, with useTmp): terminals with the same name share one dir under the global tmp root</label>
        <input type="text" id="c-tmpctx" value="${escAttr(c.context || '')}" placeholder="e.g. demo  —  letters/digits/._- only">
      </div>
      <label style="margin-top:6px">Run button position</label>
      <div class="btn-group" id="c-runh-grp">
        <button data-v="left"   ${c.runButtonH === 'left' ? 'class=active' : ''}>Left</button>
        <button data-v="center" ${c.runButtonH === 'center' ? 'class=active' : ''}>Center</button>
        <button data-v="right"  ${(!c.runButtonH || c.runButtonH === 'right') ? 'class=active' : ''}>Right</button>
      </div>
      <div class="btn-group" id="c-runv-grp" style="margin-top:4px">
        <button data-v="top"    ${c.runButtonV !== 'bottom' ? 'class=active' : ''}>Top</button>
        <button data-v="bottom" ${c.runButtonV === 'bottom' ? 'class=active' : ''}>Bottom</button>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Run font size</label>${fontSizeInputHTML('c-runfs', c.runFontSize, '14px (button)')}</div>
        <div><label>Run font family</label>${fontFamilyPickerHTML('c-runff', c.runFontFamily)}</div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label>${fontSizeInputHTML('c-fs', c.fontSize, '64px')}</div>
        <div><label>Font family</label>${fontFamilyPickerHTML('c-ff', c.fontFamily, FONT_PICKER_DEFAULT_MONO)}</div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Background</label>${colorPickerHTML('c-bg', c.background || '', '#1e1e1e')}</div>
        <div><label>Text color</label>${colorPickerHTML('c-col', c.color || '', '#f0f0f0')}</div>
      </div>
      <h3 style="margin-top:12px">Code splice (optional)</h3>
      <label>Use code element (writes its current source to a file before running, restores after)</label>
      ${codeElementPickerHTML('c-usecode-id', c.useCodeId || '')}
      <label style="margin-top:6px">Target file (overrides; falls back to code's <code>file</code> when dynamic)</label>
      <input type="text" id="c-tgtfile" value="${escAttr(c.targetFile || '')}" placeholder="e.g. main.go">
      <div style="margin-top:8px"><button id="c-run" style="width:100%;background:#2a4a2a;border:1px solid #3a6a3a;color:#fff;padding:6px;border-radius:3px;cursor:pointer">▶ Test run</button></div>
      <pre id="c-run-out" style="margin-top:6px;max-height:200px;overflow:auto;background:#111;color:#ddd;padding:8px;border-radius:3px;font-size:12px;display:none;white-space:pre-wrap;"></pre>
    `;
    case 'chart': {
      const chartType = c.type || 'bar';
      const isScatter = chartType === 'scatter';
      const isPieish = chartType === 'pie' || chartType === 'doughnut';
      const cats = Array.isArray(c.categories) ? c.categories : [];
      const series = Array.isArray(c.series) ? c.series : [];
      const yAxis = c.yAxis || {};
      const xAxis = c.xAxis || {};
      const legend = c.legend || {};
      const style = c.style || {};

      // Build the data panel — categorical (values) or scatter (points).
      let dataPanel = '';
      if (isScatter) {
        // One picker per series: header has the series name; below it a
        // small two-column table of (X, Y) points.
        let blocks = '';
        for (let s = 0; s < series.length; s++) {
          const seriesName = (series[s] && series[s].name) || ('Series ' + (s + 1));
          const points = (series[s] && Array.isArray(series[s].points)) ? series[s].points : [];
          let pointRows = '';
          for (let p = 0; p < points.length; p++) {
            const pt = points[p] || {};
            pointRows += `<tr>`
              + `<td><input type="number" step="any" data-pt-ser="${s}" data-pt-idx="${p}" data-pt-axis="x" value="${(pt.x === undefined || pt.x === null || Number.isNaN(pt.x)) ? '' : pt.x}" style="width:100%;box-sizing:border-box;padding:2px"></td>`
              + `<td><input type="number" step="any" data-pt-ser="${s}" data-pt-idx="${p}" data-pt-axis="y" value="${(pt.y === undefined || pt.y === null || Number.isNaN(pt.y)) ? '' : pt.y}" style="width:100%;box-sizing:border-box;padding:2px"></td>`
              + `<td style="width:24px;text-align:center"><button data-pt-del-ser="${s}" data-pt-del-idx="${p}" title="Delete point" style="padding:0 4px">×</button></td>`
              + `</tr>`;
          }
          blocks += `
          <div style="margin-top:6px;border:1px solid #333;border-radius:3px;padding:4px">
            <div style="display:flex;align-items:center;gap:6px;margin-bottom:4px">
              <input type="text" data-ser-name-idx="${s}" value="${escAttr(seriesName)}" style="flex:1;padding:2px;font-weight:600">
              <button data-pt-add-ser="${s}" title="Add point">+ Point</button>
            </div>
            <table style="width:100%;border-collapse:collapse;font-size:12px">
              <thead><tr><th style="text-align:left;font-size:11px;color:#888;padding:2px 4px">X</th><th style="text-align:left;font-size:11px;color:#888;padding:2px 4px">Y</th><th></th></tr></thead>
              <tbody>${pointRows}</tbody>
            </table>
          </div>`;
        }
        dataPanel = `
        <h3 style="margin-top:10px">Data (X, Y points)</h3>
        <div class="muted" style="font-size:11px;margin-bottom:4px">
          Each series holds its own list of (X, Y) points.
        </div>
        ${blocks}
        <div class="btn-group" style="margin-top:6px;flex-wrap:wrap">
          <button id="c-chart-add-series">+ Series</button>
          <button id="c-chart-del-series">− Series</button>
        </div>`;
      } else {
        // Categorical: spreadsheet of categories (rows) × series (columns).
        const colCount = series.length;
        let dataRows = '';
        for (let r = 0; r < cats.length; r++) {
          let cells = `<td><input type="text" data-cat-idx="${r}" value="${escAttr(cats[r] || '')}" style="width:100%;box-sizing:border-box;padding:2px"></td>`;
          for (let s = 0; s < colCount; s++) {
            const v = series[s] && Array.isArray(series[s].values) ? series[s].values[r] : '';
            cells += `<td><input type="number" step="any" data-ser-idx="${s}" data-row-idx="${r}" value="${(v === null || v === undefined || Number.isNaN(v)) ? '' : v}" style="width:100%;box-sizing:border-box;padding:2px"></td>`;
          }
          dataRows += `<tr>${cells}</tr>`;
        }
        let headerCells = `<th style="text-align:left;padding:2px 4px;font-size:11px;color:#888">Category</th>`;
        for (let s = 0; s < colCount; s++) {
          headerCells += `<th style="padding:2px 4px;font-size:11px;color:#888"><input type="text" data-ser-name-idx="${s}" value="${escAttr(series[s] && series[s].name || ('Series ' + (s + 1)))}" style="width:100%;box-sizing:border-box;padding:2px;font-weight:600"></th>`;
        }
        const seriesBtns = isPieish
          ? `<button id="c-chart-add-row">+ Slice</button><button id="c-chart-del-row">− Slice</button>`
          : `<button id="c-chart-add-row">+ Row</button><button id="c-chart-del-row">− Row</button><button id="c-chart-add-series">+ Series</button><button id="c-chart-del-series">− Series</button>`;
        dataPanel = `
        <h3 style="margin-top:10px">Data</h3>
        <div class="muted" style="font-size:11px;margin-bottom:4px">
          ${isPieish ? 'Each row is one slice. Pie / doughnut use the first series only.' : 'First column = X axis category. Other columns = series values.'}
        </div>
        <div style="overflow:auto;max-height:280px;border:1px solid #333;border-radius:3px">
          <table id="c-chart-data" style="width:100%;border-collapse:collapse;font-size:12px">
            <thead><tr>${headerCells}</tr></thead>
            <tbody>${dataRows}</tbody>
          </table>
        </div>
        <div class="btn-group" style="margin-top:6px;flex-wrap:wrap">
          ${seriesBtns}
          <button id="c-chart-paste-csv">Paste CSV…</button>
        </div>`;
      }
      return `
      <div class="grid-2">
        <div>
          <label>Type</label>
          <select id="c-chart-type">
            <option value="bar"      ${chartType === 'bar' ? 'selected' : ''}>Bar</option>
            <option value="line"     ${chartType === 'line' ? 'selected' : ''}>Line</option>
            <option value="area"     ${chartType === 'area' ? 'selected' : ''}>Area</option>
            <option value="pie"      ${chartType === 'pie' ? 'selected' : ''}>Pie</option>
            <option value="doughnut" ${chartType === 'doughnut' ? 'selected' : ''}>Doughnut</option>
            <option value="scatter"  ${chartType === 'scatter' ? 'selected' : ''}>Scatter</option>
          </select>
        </div>
        <div></div>
      </div>
      <label style="margin-top:6px">Title</label>
      <input type="text" id="c-chart-title" value="${escAttr(c.title || '')}">
      <label style="margin-top:6px">Subtitle</label>
      <input type="text" id="c-chart-subtitle" value="${escAttr(c.subtitle || '')}">

      ${dataPanel}

      <h3 style="margin-top:10px">Axes</h3>
      <div class="grid-2">
        <div>
          <label>X label</label>
          <input type="text" id="c-chart-xlabel" value="${escAttr(xAxis.label || '')}">
        </div>
        <div>
          <label>Y label</label>
          <input type="text" id="c-chart-ylabel" value="${escAttr(yAxis.label || '')}">
        </div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label style="display:flex;align-items:center;gap:6px">
            <input type="checkbox" id="c-chart-xgrid" ${xAxis.grid ? 'checked' : ''}> X grid
          </label>
        </div>
        <div>
          <label style="display:flex;align-items:center;gap:6px">
            <input type="checkbox" id="c-chart-ygrid" ${yAxis.grid ? 'checked' : ''}> Y grid
          </label>
        </div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Y format</label>
          <select id="c-chart-yfmt">
            <option value=""  ${!yAxis.format ? 'selected' : ''}>none</option>
            <option value="%" ${yAxis.format === '%' ? 'selected' : ''}>percent (×100)</option>
            <option value="$" ${yAxis.format === '$' ? 'selected' : ''}>$ currency</option>
            <option value="k" ${yAxis.format === 'k' ? 'selected' : ''}>k / M suffix</option>
            <option value="M" ${yAxis.format === 'M' ? 'selected' : ''}>M / B suffix</option>
          </select>
        </div>
        <div></div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Y min</label>
          <input type="number" step="any" id="c-chart-ymin" value="${yAxis.min === null || yAxis.min === undefined ? '' : yAxis.min}" placeholder="auto">
        </div>
        <div>
          <label>Y max</label>
          <input type="number" step="any" id="c-chart-ymax" value="${yAxis.max === null || yAxis.max === undefined ? '' : yAxis.max}" placeholder="auto">
        </div>
      </div>

      <h3 style="margin-top:10px">Legend</h3>
      <div class="grid-2">
        <div>
          <label style="display:flex;align-items:center;gap:6px">
            <input type="checkbox" id="c-chart-legend-show" ${legend.show ? 'checked' : ''}> Show legend
          </label>
        </div>
        <div>
          <label>Position</label>
          <select id="c-chart-legend-pos">
            <option value="bottom" ${(!legend.position || legend.position === 'bottom') ? 'selected' : ''}>bottom</option>
            <option value="top"    ${legend.position === 'top' ? 'selected' : ''}>top</option>
          </select>
        </div>
      </div>

      <h3 style="margin-top:10px">Style</h3>
      <div class="grid-2">
        <div><label>Background</label>${colorPickerHTML('c-chart-bg', style.background || '', 'transparent')}</div>
        <div><label>Text color</label>${colorPickerHTML('c-chart-fg', style.color || '', 'theme')}</div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label>${fontSizeInputHTML('c-chart-fs', style.fontSize, 'auto')}</div>
        <div></div>
      </div>
      `;
    }
    case 'table': {
      const rows = Array.isArray(c.rows) ? c.rows : [];
      const cols = Array.isArray(c.columns) ? c.columns : [];
      const border = c.border || { color: '#cccccc', width: 0 };
      const pad = Number.isFinite(c.cellPadding) ? c.cellPadding : 8;
      return `
      <div class="muted" style="font-size:12px;margin-bottom:6px">
        ${rows.length} row${rows.length === 1 ? '' : 's'} ×
        ${cols.length || (rows[0]?.cells?.length || 0)} col${(cols.length || (rows[0]?.cells?.length || 0)) === 1 ? '' : 's'}.
        Click to select; double-click a cell to edit (markdown).
      </div>
      <div class="grid-2">
        <div><label>Rows</label><input type="number" id="c-tbl-rows" min="1" value="${rows.length}"></div>
        <div><label>Cols</label><input type="number" id="c-tbl-cols" min="1" value="${cols.length || (rows[0]?.cells?.length || 0)}"></div>
      </div>
      <div class="btn-group" style="margin-top:6px;flex-wrap:wrap">
        <button id="c-tbl-add-row">+ Row</button>
        <button id="c-tbl-del-row">− Row</button>
        <button id="c-tbl-add-col">+ Col</button>
        <button id="c-tbl-del-col">− Col</button>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-tbl-hdr" ${c.headerRow ? 'checked' : ''}> Header row</label>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Border color</label>${colorPickerHTML('c-tbl-bcol', border.color || '#cccccc')}</div>
        <div><label>Border width</label><input type="number" id="c-tbl-bw" min="0" value="${border.width || 0}"></div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Cell padding</label><input type="number" id="c-tbl-pad" min="0" value="${pad}"></div>
        <div><label>Font size</label>${fontSizeInputHTML('c-tbl-fs', c.fontSize, '64px')}</div>
      </div>
      <div style="margin-top:6px">
        <label>Font family</label>
        ${fontFamilyPickerHTML('c-tbl-ff', c.fontFamily)}
      </div>
      <div style="margin-top:6px">
        <label>Text color</label>
        ${colorPickerHTML('c-tbl-col', c.color || '#222222')}
      </div>

      <h3 style="margin-top:12px">Row heights <span class="muted" style="font-weight:normal;font-size:11px">(empty = auto)</span></h3>
      <div id="c-tbl-rowh-grid" style="display:grid;grid-template-columns:repeat(auto-fill,minmax(72px,1fr));gap:4px">
        ${rows.map((r, ri) => `
          <label style="font-size:11px;display:flex;flex-direction:column;gap:2px">
            <span class="muted">R${ri + 1}</span>
            <input type="number" data-rowh="${ri}" min="0" placeholder="auto" value="${(r && Number.isFinite(r.height) && r.height > 0) ? r.height : ''}">
          </label>
        `).join('')}
      </div>

      <h3 style="margin-top:12px">Column widths <span class="muted" style="font-weight:normal;font-size:11px">(empty = auto)</span></h3>
      <div id="c-tbl-colw-grid" style="display:grid;grid-template-columns:repeat(auto-fill,minmax(72px,1fr));gap:4px">
        ${(cols.length ? cols : new Array(rows[0]?.cells?.length || 0).fill({})).map((co, ci) => `
          <label style="font-size:11px;display:flex;flex-direction:column;gap:2px">
            <span class="muted">C${ci + 1}</span>
            <input type="number" data-colw="${ci}" min="0" placeholder="auto" value="${(co && Number.isFinite(co.width) && co.width > 0) ? co.width : ''}">
          </label>
        `).join('')}
      </div>
      `;
    }
    case 'container': {
      const bg = c.background || {};
      const childCount = Array.isArray(c.children) ? c.children.length : 0;
      const shape = c.shape === 'ellipse' ? 'ellipse' : 'rect';
      return `
      <div class="muted" style="font-size:12px;margin-bottom:6px">
        ${childCount} child${childCount === 1 ? '' : 'ren'}. Double-click the container to edit children.
      </div>
      <label>Shape</label>
      <div class="btn-group" id="c-shape-grp">
        <button data-v="rect"    ${shape === 'rect'    ? 'class=active' : ''}>Rectangle</button>
        <button data-v="ellipse" ${shape === 'ellipse' ? 'class=active' : ''}>Ellipse / Circle</button>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Background color</label>${colorPickerHTML('c-bg-col', bg.color || '', 'None')}</div>
        <div><label>Background image (path/URL)</label>
          <div class="inline-pick">
            <input type="text" id="c-bg-img" value="${escAttr(bg.image || '')}">
            <button id="c-bg-img-browse" type="button" title="Pick from assets/">Browse…</button>
          </div>
        </div>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-clip" ${c.clipOverflow !== false ? 'checked' : ''}> Clip children to container box</label>
      </div>
      `;
    }
    default: return '<div class="empty-msg">Unknown type.</div>';
  }
}

// Build a default action object for a newly-added Type entry. Pulls the
// element's current property values for the `to` target so the user has
// a sensible starting point (zero-distance moves are easy to tweak).
// First action on an element defaults to On-load; subsequent actions default
// to After-prev so a chain plays automatically without extra clicks.
// Build a fresh slide-level action targeting `el` (or no element when null).
// First action on a target defaults to On-load; subsequent actions targeting
// the same element default to After-prev so a chain plays automatically.
function defaultSlideActionFor(sl, target, typeKey) {
  const el = target;
  const targetID = el ? el.id : '';
  const existing = Array.isArray(sl.actions)
    ? sl.actions.filter(x => x.target === targetID).length : 0;
  const trigger = existing === 0 ? 'auto' : 'after-previous';
  const base = { target: targetID, trigger, duration: 500 };
  switch (typeKey) {
    case 'fade-in': case 'fade-out': case 'zoom-in':
      return { ...base, type: typeKey };
    case 'fly-in': case 'wipe':
      return { ...base, type: typeKey, direction: 'left' };
    case 'spin':
      return { ...base, type: 'spin', duration: 1000, loop: false };
    case 'wait':
      return { ...base, type: 'wait', duration: 1000 };
    case 'move': {
      const vp = el ? visiblePos(el) : { x: 0, y: 0 };
      // Offset the default destination so the ghost lands clear of the element
      // and is immediately grabbable (drag-to-set). A zero-delta default would
      // hide the ghost under the element, forcing the author to type numbers.
      return { ...base, to: { position: { x: Math.max(0, vp.x + 160), y: Math.max(0, vp.y + 120) } } };
    }
    case 'move-start': {
      // Destination is pinned to the element's start position; syncMoveStart
      // (and the server's model.ResolveMoveStart) keep it there.
      const vp = el ? visiblePos(el) : { x: 0, y: 0 };
      return { ...base, type: 'move-start', to: { position: { x: vp.x, y: vp.y } } };
    }
    case 'resize': {
      const vs = el ? visibleSize(el) : { w: 0, h: 0 };
      // Default to a visibly larger box so the resize handles are reachable.
      return { ...base, to: { size: { w: Math.round((vs.w || 100) * 1.3), h: Math.round((vs.h || 100) * 1.3) } } };
    }
    case 'rotate':
      // Default to a +30° turn so the ghost is visibly rotated and the rotate
      // handle is offset from the element's own.
      return { ...base, to: { transform: { rotate: (el ? (el.transform?.rotate || 0) : 0) + 30 } } };
    case 'opacity':
      return { ...base, to: { opacity: 1 } };
    case 'color':
      return { ...base, to: { color: '#222222' } };
    case 'bg':
      return { ...base, to: { background: '#ffffff' } };
  }
  return { ...base, type: 'fade-in' };
}

// Convert an existing slide action to a new type. Preserves target/trigger/
// duration/delay/easing but resets the type-specific fields.
function convertSlideActionType(a, typeKey, sl) {
  const target = resolveActionTarget(sl, a);
  const fresh = defaultSlideActionFor(sl, target, typeKey);
  fresh.target   = a.target || '';
  fresh.trigger  = a.trigger || 'click';
  fresh.duration = a.duration || 500;
  if (a.delay)  fresh.delay  = a.delay;
  if (a.easing) fresh.easing = a.easing;
  return fresh;
}

// openTimeline shows the Timeline tab of the bottom pane — where slide
// actions are seen and edited. Used by the toolbar "Actions" button, the
// inspector's Animation button and the element context menu.
function openTimeline() {
  const tab = document.querySelector('[data-pane-tab="timeline"]');
  if (tab) tab.click();
}

// wirePanelResize gives the rail (slide thumbnails) and inspector (right
// properties pane) draggable edges so authors can size them to taste. The
// chosen widths persist to localStorage so each browser remembers its layout
// across reloads. Bounds keep either side from squeezing the canvas to
// nothing.
function wirePanelResize() {
  const app = document.querySelector('.app');
  if (!app) return;
  const RAIL_KEY = 'slides:editor:railW';
  const INSP_KEY = 'slides:editor:inspectorW';
  const apply = (cssVar, lsKey) => {
    const v = parseInt(localStorage.getItem(lsKey) || '', 10);
    if (Number.isFinite(v) && v > 0) app.style.setProperty(cssVar, v + 'px');
  };
  try { apply('--rail-w',     RAIL_KEY); } catch {}
  try { apply('--inspector-w', INSP_KEY); } catch {}

  function attach(handleId, cssVar, lsKey, min, max, fromLeft) {
    const handle = document.getElementById(handleId);
    if (!handle) return;
    handle.addEventListener('mousedown', e => {
      e.preventDefault();
      handle.classList.add('dragging');
      const startX = e.clientX;
      const startW = parseInt(getComputedStyle(app).getPropertyValue(cssVar), 10) || 0;
      const onMove = ev => {
        const dx = ev.clientX - startX;
        let w = fromLeft ? startW + dx : startW - dx;
        if (w < min) w = min;
        if (w > max) w = max;
        app.style.setProperty(cssVar, w + 'px');
        // The grid's 1fr canvas column resizes automatically, but the slide
        // preview inside is scaled via transform: scale() set by fitCanvas.
        // Recompute it live (once per frame) so the slide stays centered and
        // uses every pixel the user just freed up (or gives back the space).
        fitCanvasRAF();
      };
      const onUp = () => {
        document.removeEventListener('mousemove', onMove);
        document.removeEventListener('mouseup', onUp);
        handle.classList.remove('dragging');
        const w = parseInt(getComputedStyle(app).getPropertyValue(cssVar), 10);
        if (Number.isFinite(w) && w > 0) {
          try { localStorage.setItem(lsKey, String(w)); } catch {}
        }
      };
      document.addEventListener('mousemove', onMove);
      document.addEventListener('mouseup', onUp);
    });
    // Double-click resets to the CSS default (clears the override).
    handle.addEventListener('dblclick', () => {
      app.style.removeProperty(cssVar);
      try { localStorage.removeItem(lsKey); } catch {}
      if (typeof fitCanvas === 'function') fitCanvas();
    });
  }

  attach('rail-handle',      '--rail-w',      RAIL_KEY, 140, 600, true);
  attach('inspector-handle', '--inspector-w', INSP_KEY, 200, 800, false);

  // Rail thumbnails scale their inner .slide-canvas via a transform set once
  // by fitThumb at render time. When the rail itself changes width (handle
  // drag, double-click reset, window resize) the scale is stale until the
  // rail re-renders. A ResizeObserver on the rail re-fits every visible
  // thumb in place, no rebuild required.
  if (typeof ResizeObserver === 'function') {
    const rail = document.querySelector('.rail');
    if (rail) {
      const ro = new ResizeObserver(() => {
        if (typeof fitThumbs !== 'function') return;
        fitThumbs(document.querySelectorAll('#rail-list .thumb-frame'));
      });
      ro.observe(rail);
    }
  }
}

// ─── Floating keybindings panel ──────────────────────────────────────────
//
// Same chrome as the actions panel (drag header, resize grip, X close,
// geometry persisted to localStorage). Lists three actions — next, prev,
// run — and lets the author bind multiple keys per action. Bindings live
// under `slides.keybindings` (managed by /static/keybindings.js) and are
// shared with the viewer.

const KB_PANEL_KEY = 'slides.keybindingsPanel';

function loadKbPanelState() {
  try { const raw = localStorage.getItem(KB_PANEL_KEY); if (raw) return JSON.parse(raw); } catch {}
  return null;
}
function saveKbPanelState(s) {
  try { localStorage.setItem(KB_PANEL_KEY, JSON.stringify(s)); } catch {}
}

function wireKbPanelChrome() {
  const panel = $('keybindings-panel');
  if (!panel || panel.dataset.wired === '1') return;
  panel.dataset.wired = '1';

  const saved = loadKbPanelState() || {};
  // Keybindings opens fullscreen — matching the Deck panel. Drag/resize
  // still work during the session, but every open re-snaps to the viewport.
  fitKbPanelToViewport(panel);
  if (saved.open) panel.hidden = false;

  function persist() {
    const r = panel.getBoundingClientRect();
    saveKbPanelState({
      x: Math.round(r.left), y: Math.round(r.top),
      w: Math.round(r.width), h: Math.round(r.height),
      open: !panel.hidden,
    });
  }

  const head = panel.querySelector('[data-drag-handle]');
  if (head) {
    head.addEventListener('mousedown', e => {
      if (e.target.closest('button')) return;
      e.preventDefault();
      const r = panel.getBoundingClientRect();
      const ox = e.clientX - r.left, oy = e.clientY - r.top;
      function move(ev) {
        const nx = Math.max(0, Math.min(window.innerWidth  - 60, ev.clientX - ox));
        const ny = Math.max(0, Math.min(window.innerHeight - 30, ev.clientY - oy));
        panel.style.left = nx + 'px';
        panel.style.top  = ny + 'px';
      }
      function up() {
        document.removeEventListener('mousemove', move);
        document.removeEventListener('mouseup', up);
        persist();
      }
      document.addEventListener('mousemove', move);
      document.addEventListener('mouseup', up);
    });
  }

  const grip = panel.querySelector('[data-resize-handle]');
  if (grip) {
    grip.addEventListener('mousedown', e => {
      e.preventDefault();
      const r = panel.getBoundingClientRect();
      const ox = e.clientX, oy = e.clientY;
      const baseW = r.width, baseH = r.height;
      function move(ev) {
        panel.style.width  = Math.max(280, baseW + (ev.clientX - ox)) + 'px';
        panel.style.height = Math.max(200, baseH + (ev.clientY - oy)) + 'px';
      }
      function up() {
        document.removeEventListener('mousemove', move);
        document.removeEventListener('mouseup', up);
        persist();
      }
      document.addEventListener('mousemove', move);
      document.addEventListener('mouseup', up);
    });
  }

  const closeBtn = $('keybindings-panel-close');
  if (closeBtn) closeBtn.onclick = () => { panel.hidden = true; persist(); };

  const toggle = $('btn-keybindings');
  if (toggle) {
    toggle.onclick = () => {
      panel.hidden = !panel.hidden;
      if (!panel.hidden) {
        fitKbPanelToViewport(panel);
        renderKbPanel();
      }
      persist();
    };
  }

  // Keep the panel filling the viewport when the window resizes while it's
  // open, unless the user has dragged/resized away from fullscreen.
  window.addEventListener('resize', () => {
    if (panel.hidden) return;
    if (kbPanelIsFullscreen(panel)) fitKbPanelToViewport(panel);
  });
}

// fitKbPanelToViewport snaps the keybindings panel to fill the whole window.
// Called on init, on toggle-open, and on viewport resize when the panel
// hasn't been manually moved.
function fitKbPanelToViewport(panel) {
  Object.assign(panel.style, {
    left: '0px', top: '0px',
    right: 'auto', bottom: 'auto',
    width:  window.innerWidth  + 'px',
    height: window.innerHeight + 'px',
  });
}

// kbPanelIsFullscreen reports whether the panel still occupies the whole
// viewport. Dragging or resizing breaks this, and that's the signal we use
// to stop auto-resizing on window resize.
function kbPanelIsFullscreen(panel) {
  const r = panel.getBoundingClientRect();
  return r.left <= 1 && r.top <= 1 &&
         Math.abs(r.width  - window.innerWidth)  <= 2 &&
         Math.abs(r.height - window.innerHeight) <= 2;
}

const KB_LABELS = { next: 'Next slide', prev: 'Previous slide', run: 'Run', menu: 'Open menu', offline: 'Offline-ready mode' };
const KB_HINTS = {
  next: 'Advance to the next slide / next click-step. While the menu is open, moves the selection.',
  prev: 'Go back to the previous slide / undo last click-step. While the menu is open, moves the selection.',
  run:  'Run every terminal on the current slide (in element order) and play any audio/video. While the menu is open, opens the highlighted slide.',
  menu: 'Open a thumbnail menu of all slides; use next/prev to move the selection, run to open it.',
  offline: 'Toggle offline-ready mode in the viewer and presenter: download the whole deck so the talk survives a dropped connection.',
};

function renderKbPanel() {
  const body = $('keybindings-panel-body');
  if (!body) return;
  const b = window.SlidesKeybindings.load();
  const rows = SlidesKeybindings.ACTIONS.map(action => {
    const keys = b[action] || [];
    const chips = keys.map((k, i) => `
      <span class="kb-chip" data-action="${action}" data-idx="${i}">
        <span class="kb-chip-name">${escHTML(SlidesKeybindings.displayName(k))}</span>
        <button type="button" class="kb-chip-x" data-kb-remove title="Remove">×</button>
      </span>`).join('');
    return `
      <div class="kb-row" data-action="${action}">
        <div class="kb-row-head">
          <div class="kb-row-title">${KB_LABELS[action]}</div>
          <button type="button" class="kb-add" data-kb-add data-action="${action}">+ Add key</button>
        </div>
        <div class="kb-row-hint">${KB_HINTS[action]}</div>
        <div class="kb-chips">${chips || '<span class="empty-msg">No keys bound.</span>'}</div>
      </div>`;
  }).join('');
  body.innerHTML = `
    <div class="kb-intro">
      Press <b>+ Add key</b>, then press the key you want to bind. Bindings
      are per-browser and apply to the viewer (and the presenter, for offline-ready mode).
    </div>
    ${rows}
    <div class="kb-footer">
      <button type="button" id="kb-reset">Reset to defaults</button>
    </div>`;
  wireKbPanelBody();
}

function wireKbPanelBody() {
  const body = $('keybindings-panel-body');
  if (!body) return;

  body.querySelectorAll('[data-kb-remove]').forEach(btn => {
    btn.onclick = () => {
      const chip = btn.closest('.kb-chip');
      if (!chip) return;
      const action = chip.dataset.action;
      const idx = parseInt(chip.dataset.idx, 10);
      const b = SlidesKeybindings.load();
      if (!Array.isArray(b[action])) return;
      b[action].splice(idx, 1);
      SlidesKeybindings.save(b);
      renderKbPanel();
    };
  });

  body.querySelectorAll('[data-kb-add]').forEach(btn => {
    btn.onclick = () => {
      const action = btn.dataset.action;
      const row = btn.closest('.kb-row');
      // Replace the row's chip strip with a "press a key…" capture box. The
      // first keydown writes the binding; Esc cancels.
      const chipsEl = row.querySelector('.kb-chips');
      const original = chipsEl.innerHTML;
      chipsEl.innerHTML = '<span class="kb-capturing">Press a key… (Esc to cancel)</span>';
      const capture = e => {
        e.preventDefault();
        e.stopPropagation();
        if (e.key === 'Escape') {
          cleanup();
          chipsEl.innerHTML = original;
          return;
        }
        const k = SlidesKeybindings.canonKey(e);
        if (!k) {
          // Plain modifier press — ignore and keep capturing.
          return;
        }
        const b = SlidesKeybindings.load();
        if (!Array.isArray(b[action])) b[action] = [];
        if (!b[action].includes(k)) b[action].push(k);
        SlidesKeybindings.save(b);
        cleanup();
        renderKbPanel();
      };
      const cleanup = () => {
        window.removeEventListener('keydown', capture, true);
      };
      // Use capture-phase so we beat the editor's own keyboard shortcuts.
      window.addEventListener('keydown', capture, true);
    };
  });

  const resetBtn = $('kb-reset');
  if (resetBtn) {
    resetBtn.onclick = () => {
      // Re-save the defaults explicitly so other tabs see the storage event.
      const fresh = {};
      for (const a of SlidesKeybindings.ACTIONS) fresh[a] = SlidesKeybindings.DEFAULTS[a].slice();
      SlidesKeybindings.save(fresh);
      renderKbPanel();
    };
  }
}

function initKeybindingsPanel() {
  wireKbPanelChrome();
}

// ─── Floating change-history panel ───────────────────────────────────────
//
// Shows the per-slide change log fetched from GET /api/slide/history: each
// saved version with who/when and which elements were added/modified/removed
// (diffed from the retained snapshots server-side). View-only. Same chrome as
// the other floating panels; geometry persists under slides.historyPanel.

const HISTORY_PANEL_KEY = 'slides.historyPanel';

function loadHistoryPanelState() {
  try { const raw = localStorage.getItem(HISTORY_PANEL_KEY); if (raw) return JSON.parse(raw); } catch {}
  return null;
}
function saveHistoryPanelState(s) {
  try { localStorage.setItem(HISTORY_PANEL_KEY, JSON.stringify(s)); } catch {}
}

function fitHistoryPanelToViewport(panel) {
  Object.assign(panel.style, {
    left: '0px', top: '0px', right: 'auto', bottom: 'auto',
    width: window.innerWidth + 'px', height: window.innerHeight + 'px',
  });
}

function wireHistoryPanelChrome() {
  const panel = $('history-panel');
  if (!panel || panel.dataset.wired === '1') return;
  panel.dataset.wired = '1';

  const saved = loadHistoryPanelState() || {};
  fitHistoryPanelToViewport(panel);
  if (saved.open) { panel.hidden = false; renderHistoryPanel(); }

  function persist() {
    const r = panel.getBoundingClientRect();
    saveHistoryPanelState({
      x: Math.round(r.left), y: Math.round(r.top),
      w: Math.round(r.width), h: Math.round(r.height),
      open: !panel.hidden,
    });
  }

  const head = panel.querySelector('[data-drag-handle]');
  if (head) head.addEventListener('mousedown', e => {
    if (e.target.closest('button')) return;
    e.preventDefault();
    const r = panel.getBoundingClientRect();
    const ox = e.clientX - r.left, oy = e.clientY - r.top;
    function move(ev) {
      panel.style.left = Math.max(0, Math.min(window.innerWidth  - 60, ev.clientX - ox)) + 'px';
      panel.style.top  = Math.max(0, Math.min(window.innerHeight - 30, ev.clientY - oy)) + 'px';
    }
    function up() { document.removeEventListener('mousemove', move); document.removeEventListener('mouseup', up); persist(); }
    document.addEventListener('mousemove', move);
    document.addEventListener('mouseup', up);
  });

  const grip = panel.querySelector('[data-resize-handle]');
  if (grip) grip.addEventListener('mousedown', e => {
    e.preventDefault();
    const r = panel.getBoundingClientRect();
    const ox = e.clientX, oy = e.clientY, baseW = r.width, baseH = r.height;
    function move(ev) {
      panel.style.width  = Math.max(280, baseW + (ev.clientX - ox)) + 'px';
      panel.style.height = Math.max(200, baseH + (ev.clientY - oy)) + 'px';
    }
    function up() { document.removeEventListener('mousemove', move); document.removeEventListener('mouseup', up); persist(); }
    document.addEventListener('mousemove', move);
    document.addEventListener('mouseup', up);
  });

  const closeBtn = $('history-panel-close');
  if (closeBtn) closeBtn.onclick = () => { panel.hidden = true; persist(); };

  const toggle = $('btn-history');
  if (toggle) toggle.onclick = () => {
    panel.hidden = !panel.hidden;
    if (!panel.hidden) renderHistoryPanel();
    persist();
  };
}

function historyPanelOpen() {
  const p = $('history-panel');
  return !!p && !p.hidden;
}

// fmtAgo renders a unix-ms timestamp as a short relative time ("3m ago").
function fmtAgo(ts) {
  if (!ts) return '';
  const s = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (s < 45) return 'just now';
  if (s < 3600) return Math.round(s / 60) + 'm ago';
  if (s < 86400) return Math.round(s / 3600) + 'h ago';
  const d = new Date(ts);
  return d.toLocaleString();
}

function refsList(label, refs, color) {
  if (!refs || !refs.length) return '';
  const names = refs.map(r => escHTML(r.name || r.type || r.id)).join(', ');
  return `<div style="margin-top:2px"><span style="color:${color};font-weight:600">${label}</span> ${names}</div>`;
}

async function renderHistoryPanel() {
  const body = $('history-panel-body');
  if (!body) return;
  const id = state.currentID;
  if (!id) { body.innerHTML = '<div class="empty-msg">No slide selected.</div>'; return; }
  body.innerHTML = '<div class="empty-msg">Loading…</div>';
  let entries;
  try {
    entries = await af('/api/slide/history?id=' + encodeURIComponent(id)).then(r => r.json());
  } catch (e) {
    body.innerHTML = '<div class="empty-msg">Could not load history.</div>';
    return;
  }
  if (!historyPanelOpen()) return;       // closed while we were fetching
  if (state.currentID !== id) return;    // slide changed while we were fetching
  if (!Array.isArray(entries) || !entries.length) {
    body.innerHTML = '<div class="empty-msg">No saved history for this slide yet.</div>';
    return;
  }
  body.innerHTML = entries.map(e => {
    const who = escHTML(e.author || 'unknown');
    const when = fmtAgo(e.ts);
    let changes = '';
    if (e.baseline) {
      changes = '<div style="margin-top:2px;color:#888">earliest retained snapshot</div>';
    } else {
      changes = refsList('+ added', e.added, '#3fb950')
              + refsList('~ modified', e.modified, '#d29922')
              + refsList('− removed', e.removed, '#f85149');
      if (!changes) changes = '<div style="margin-top:2px;color:#888">no element changes</div>';
    }
    return `
      <div style="padding:8px 10px;border-bottom:1px solid #2a2a2a;font-size:12px">
        <div style="display:flex;gap:8px;align-items:baseline">
          <span style="font-weight:700;color:#cfd8e3">${who}</span>
          <span style="color:#888">${escHTML(when)}</span>
          <span style="flex:1"></span>
          <span style="color:#666;font-size:11px" title="Slide version">v${e.version}</span>
        </div>
        ${changes}
      </div>`;
  }).join('');
}

function initHistoryPanel() {
  wireHistoryPanelChrome();
}

// ─── Floating deck-settings panel ────────────────────────────────────────
//
// Same chrome as the actions/keybindings panels. The body is built from
// deckSettingsHTML(state.deck) and wired by wireDeckSettings(). Re-rendered
// whenever the panel is opened or whenever the deck changes (e.g. after a
// remote save bumps state.deck — see refreshFromRemote / loadDeck).

const DECK_PANEL_KEY = 'slides.deckPanel';

function loadDeckPanelState() {
  try { const raw = localStorage.getItem(DECK_PANEL_KEY); if (raw) return JSON.parse(raw); } catch {}
  return null;
}
function saveDeckPanelState(s) {
  try { localStorage.setItem(DECK_PANEL_KEY, JSON.stringify(s)); } catch {}
}

function wireDeckPanelChrome() {
  const panel = $('deck-panel');
  if (!panel || panel.dataset.wired === '1') return;
  panel.dataset.wired = '1';

  const saved = loadDeckPanelState() || {};
  // Deck settings opens fullscreen — the form has enough fields (theme,
  // canvas, transitions, viewer-auth references, custom CSS textareas)
  // that the old 380×520 default was cramped. Drag/resize still work
  // during the session, but every open re-snaps to the viewport.
  fitDeckPanelToViewport(panel);
  if (saved.open) panel.hidden = false;

  function persist() {
    const r = panel.getBoundingClientRect();
    saveDeckPanelState({
      x: Math.round(r.left), y: Math.round(r.top),
      w: Math.round(r.width), h: Math.round(r.height),
      open: !panel.hidden,
    });
  }

  const head = panel.querySelector('[data-drag-handle]');
  if (head) {
    head.addEventListener('mousedown', e => {
      if (e.target.closest('button')) return;
      e.preventDefault();
      const r = panel.getBoundingClientRect();
      const ox = e.clientX - r.left, oy = e.clientY - r.top;
      function move(ev) {
        const nx = Math.max(0, Math.min(window.innerWidth  - 60, ev.clientX - ox));
        const ny = Math.max(0, Math.min(window.innerHeight - 30, ev.clientY - oy));
        panel.style.left = nx + 'px';
        panel.style.top  = ny + 'px';
      }
      function up() {
        document.removeEventListener('mousemove', move);
        document.removeEventListener('mouseup', up);
        persist();
      }
      document.addEventListener('mousemove', move);
      document.addEventListener('mouseup', up);
    });
  }

  const grip = panel.querySelector('[data-resize-handle]');
  if (grip) {
    grip.addEventListener('mousedown', e => {
      e.preventDefault();
      const r = panel.getBoundingClientRect();
      const ox = e.clientX, oy = e.clientY;
      const baseW = r.width, baseH = r.height;
      function move(ev) {
        panel.style.width  = Math.max(280, baseW + (ev.clientX - ox)) + 'px';
        panel.style.height = Math.max(200, baseH + (ev.clientY - oy)) + 'px';
      }
      function up() {
        document.removeEventListener('mousemove', move);
        document.removeEventListener('mouseup', up);
        persist();
      }
      document.addEventListener('mousemove', move);
      document.addEventListener('mouseup', up);
    });
  }

  const closeBtn = $('deck-panel-close');
  if (closeBtn) closeBtn.onclick = () => { panel.hidden = true; persist(); };

  const toggle = $('btn-deck');
  if (toggle) {
    toggle.onclick = () => {
      panel.hidden = !panel.hidden;
      if (!panel.hidden) {
        fitDeckPanelToViewport(panel);
        renderDeckPanel();
      }
      persist();
    };
  }

  // Keep the panel filling the viewport when the window resizes while it's
  // open. We only adjust if the user hasn't dragged/resized away (i.e. the
  // panel still looks fullscreen) — otherwise we'd undo their manual sizing.
  window.addEventListener('resize', () => {
    if (panel.hidden) return;
    if (deckPanelIsFullscreen(panel)) fitDeckPanelToViewport(panel);
  });
}

// fitDeckPanelToViewport snaps the deck panel to (0, 0, innerWidth,
// innerHeight). Used on open and when the window resizes while the panel
// is still in its default fullscreen position.
function fitDeckPanelToViewport(panel) {
  Object.assign(panel.style, {
    left: '0px', top: '0px',
    right: 'auto', bottom: 'auto',
    width:  window.innerWidth  + 'px',
    height: window.innerHeight + 'px',
  });
}

// deckPanelIsFullscreen reports whether the panel still occupies the whole
// viewport. The user dragging or resizing breaks this, and that's the
// signal we use to stop auto-resizing on window resize.
function deckPanelIsFullscreen(panel) {
  const r = panel.getBoundingClientRect();
  // Allow a few pixels of slack to absorb sub-pixel rounding from CSS.
  return r.left <= 1 && r.top <= 1 &&
         Math.abs(r.width  - window.innerWidth)  <= 2 &&
         Math.abs(r.height - window.innerHeight) <= 2;
}

// Re-render the panel body for the current deck. Safe to call when the deck
// hasn't loaded yet (state.deck is null) — we just leave the body as-is.
function renderDeckPanel() {
  const panel = $('deck-panel');
  const body  = $('deck-panel-body');
  if (!panel || !body) return;
  if (!state.deck) {
    body.innerHTML = '<div class="empty-msg">Deck not loaded.</div>';
    return;
  }
  body.innerHTML = deckSettingsHTML(state.deck);
  wireDeckTabs(body);
  wireDeckSettings();
}

function initDeckPanel() {
  wireDeckPanelChrome();
  renderDeckPanel();
}

// Parse "rotate(<n>deg) scale(<n>,<n>) skew(<n>deg,<n>deg)" into its
// component values so partial action updates can preserve the unmentioned
// axes (e.g. a rotate-only action keeps the existing scale).
function parseTransformPreview(s) {
  const out = { rotate: 0, sx: 1, sy: 1, skx: 0, sky: 0 };
  if (!s) return out;
  const r = s.match(/rotate\(([-\d.]+)deg\)/);
  if (r) out.rotate = parseFloat(r[1]);
  const sc = s.match(/scale\(([-\d.]+)\s*,\s*([-\d.]+)\)/);
  if (sc) { out.sx = parseFloat(sc[1]); out.sy = parseFloat(sc[2]); }
  const sk = s.match(/skew\(([-\d.]+)deg\s*,\s*([-\d.]+)deg\)/);
  if (sk) { out.skx = parseFloat(sk[1]); out.sky = parseFloat(sk[2]); }
  return out;
}

// applyToPreview computes the post-action style state. When an `action`
// is passed (with a Direction set), rotate targets are unwrapped so the
// CSS animation goes cw / ccw / shortest as authored.
function applyToPreview(prev, to, action) {
  const next = { ...prev };
  if (to.position) {
    if (typeof to.position.x === 'number') next.left = to.position.x + 'px';
    if (typeof to.position.y === 'number') next.top  = to.position.y + 'px';
  }
  if (to.size) {
    if (typeof to.size.w === 'number') next.width  = to.size.w + 'px';
    if (typeof to.size.h === 'number') next.height = to.size.h + 'px';
  }
  if (to.transform) {
    const cur = parseTransformPreview(prev.transform);
    const t = to.transform;
    if (typeof t.rotate === 'number') cur.rotate = t.rotate;
    // Treat zero scale/skew components as "inherit" (see the same
    // comment in viewer.html applyTo for the round-trip rationale).
    if (t.scale) {
      if (typeof t.scale.x === 'number' && t.scale.x !== 0) cur.sx = t.scale.x;
      if (typeof t.scale.y === 'number' && t.scale.y !== 0) cur.sy = t.scale.y;
    }
    if (t.skew) {
      if (typeof t.skew.x === 'number' && t.skew.x !== 0) cur.skx = t.skew.x;
      if (typeof t.skew.y === 'number' && t.skew.y !== 0) cur.sky = t.skew.y;
    }
    // Direction-aware rotate: when the action carries a `direction`
    // (cw / ccw / shortest) and a numeric rotate target, rewrite the
    // unwrapped end angle so CSS interpolation goes the chosen way.
    // Same logic as adjustRotateForDirection in viewer.html.
    if (typeof t.rotate === 'number' && action) {
      const r0 = parseTransformPreview(prev.transform).rotate;
      const cwDelta = ((cur.rotate - r0) % 360 + 360) % 360;
      const ccwDelta = cwDelta === 0 ? 0 : cwDelta - 360;
      const dir = action.direction || 'shortest';
      let delta;
      if (dir === 'cw')      delta = cwDelta === 0 ? 360 : cwDelta;
      else if (dir === 'ccw') delta = cwDelta === 0 ? -360 : ccwDelta;
      else                    delta = (cwDelta <= 180) ? cwDelta : ccwDelta;
      cur.rotate = r0 + delta;
    }
    next.transform = `rotate(${cur.rotate}deg) scale(${cur.sx},${cur.sy}) skew(${cur.skx}deg,${cur.sky}deg)`;
  }
  if (typeof to.opacity === 'number') next.opacity = String(to.opacity);
  if (to.color)      next.color = to.color;
  if (to.background) next.background = to.background;
  return next;
}

function diffPropsPreview(from, to) {
  const keys = ['left', 'top', 'width', 'height', 'transform', 'opacity', 'color', 'background'];
  const f = {}, t = {};
  const changed = [];
  for (const k of keys) {
    if (from[k] !== to[k]) { f[k] = from[k]; t[k] = to[k]; changed.push(k); }
  }
  return changed.length ? [f, t, changed] : null;
}

// Commit the keys WAAPI animated to inline style. Avoids Object.assign of
// the full target — a parallel with-previous animation may be writing
// other properties on the same node.
function commitChanged(node, next, changed) {
  for (const k of changed) {
    if (next[k] !== undefined) node.style[k] = next[k];
  }
}

function playCannedPreview(node, a) {
  const type      = a.type      || 'fade-in';
  const direction = a.direction || 'left';
  node.style.setProperty('--anim-dur',   (a.duration ?? 500) + 'ms');
  node.style.setProperty('--anim-delay', (a.delay    || 0)   + 'ms');
  node.style.setProperty('--anim-ease',  a.easing || 'ease');
  if (a.loop) node.style.setProperty('--anim-iter', 'infinite');
  else        node.style.removeProperty('--anim-iter');
  if (type === 'fly-in') {
    const dist = '80px';
    let dx = '0px', dy = '0px';
    if (direction === 'left')  dx =  dist;
    if (direction === 'right') dx = '-' + dist;
    if (direction === 'up')    dy =  dist;
    if (direction === 'down')  dy = '-' + dist;
    node.style.setProperty('--anim-dir-x', dx);
    node.style.setProperty('--anim-dir-y', dy);
  }
  if (type === 'wipe') {
    const from = {
      left:  'inset(0 100% 0 0)',
      right: 'inset(0 0 0 100%)',
      up:    'inset(100% 0 0 0)',
      down:  'inset(0 0 100% 0)',
    }[direction] || 'inset(0 100% 0 0)';
    node.style.setProperty('--anim-wipe-from', from);
  }
  node.classList.remove(...[...node.classList].filter(c => c.startsWith('anim-')));
  void node.offsetWidth;
  node.classList.add('anim-' + type);
}

// ─── Whole-slide action preview (A5) ─────────────────────────────────────
//
// Plays every element's auto chain in parallel, then steps through each
// click cluster on a fixed 700ms pause. Hide click-trigger entrance
// elements at start; reveal them as their cluster fires. At end, re-render
// the canvas to restore the saved base state.

let slidePreviewActive = false;
let slidePreviewAbort  = false;
// Promise that resolves when the currently-running preview's cleanup has
// finished. Callers that need to wait for a hard stop (e.g. selectSlide,
// which is about to repaint the canvas) await this. Reset to null on idle.
let slidePreviewDone   = null;

function stopSlidePreview() {
  slidePreviewAbort = true;
}

// Stop any in-flight preview and wait until it's torn down. Safe to call
// when nothing is running. Used by selectSlide so a preview started on the
// outgoing slide can't write to the incoming slide's DOM.
async function awaitPreviewStopped() {
  if (!slidePreviewActive) return;
  slidePreviewAbort = true;
  if (slidePreviewDone) {
    try { await slidePreviewDone; } catch {}
  }
}

async function playSlideSequence() {
  if (slidePreviewActive) return;
  const sl = state.currentSlide;
  if (!sl) return;
  slidePreviewActive = true;
  slidePreviewAbort  = false;
  // Track when the cleanup tail finishes so awaitPreviewStopped() can join.
  let resolveDone;
  slidePreviewDone = new Promise(r => { resolveDone = r; });
  $('btn-play').style.display = 'none';
  $('btn-stop').style.display = '';

  // Snapshot per-target DOM state. The action timeline is one big list that
  // can interleave targets; init entries are already folded into the canvas
  // by renderCanvas, so we only walk non-init actions here.
  const actions = (Array.isArray(sl.actions) ? sl.actions : []).filter(a => a.trigger !== 'init');

  // states keyed by target ID -> { node, cur }
  const states = new Map();
  function ensureState(target) {
    if (!target) return null;
    let st = states.get(target);
    if (st) return st;
    const node = document.querySelector(`#canvas-scaler .el[data-id="${CSS.escape(target)}"]`);
    if (!node) return null;
    st = {
      node,
      cur: {
        left: node.style.left, top: node.style.top,
        width: node.style.width, height: node.style.height,
        transform: node.style.transform,
        opacity: node.style.opacity || '1',
        color: node.style.color || '',
        background: node.style.background || '',
      },
    };
    states.set(target, st);
    return st;
  }

  // Hide targets whose first non-init action is a click-trigger canned
  // entrance (matches viewer behaviour: such elements appear on first click).
  const firstActionByTarget = new Map();
  for (let i = 0; i < actions.length; i++) {
    if (!firstActionByTarget.has(actions[i].target)) firstActionByTarget.set(actions[i].target, actions[i]);
  }
  for (const [target, a] of firstActionByTarget) {
    if (a.trigger === 'click' && !a.to) {
      const st = ensureState(target);
      if (st) st.node.style.visibility = 'hidden';
    }
  }

  async function playOne(action) {
    if (slidePreviewAbort) return;
    if (action.type === 'wait') {
      await new Promise(r => setTimeout(r, (action.duration || 0) + (action.delay || 0)));
      return;
    }
    const st = ensureState(action.target);
    if (!st) return;
    if (action.to) {
      const next = applyToPreview(st.cur, action.to, action);
      const diff = diffPropsPreview(st.cur, next);
      // Project synchronously so a with-previous sibling started in the
      // same tick computes its `from` against this action's `to`.
      st.cur = next;
      if (diff) {
        const [from, to, changed] = diff;
        const dur = action.duration ?? 500;
        if (dur === 0) {
          if (action.delay) await new Promise(r => setTimeout(r, action.delay));
          commitChanged(st.node, next, changed);
        } else {
          const anim = st.node.animate([from, to], {
            duration: dur,
            delay:    action.delay    || 0,
            easing:   action.easing   || 'ease',
            fill: 'forwards',
          });
          await new Promise(r => { anim.onfinish = r; setTimeout(r, dur + (action.delay || 0) + 100); });
          try { anim.cancel(); } catch {}
          commitChanged(st.node, next, changed);
        }
      }
    } else {
      st.node.style.visibility = '';
      playCannedPreview(st.node, action);
      await new Promise(r => setTimeout(r, (action.duration ?? 500) + (action.delay || 0) + 50));
    }
  }

  // Build chains/clusters in slide-action order. An auto chain starts at
  // every auto trigger; a click cluster starts at every click trigger.
  // after-previous / with-previous followers extend whichever chain or
  // cluster is currently being built. with-previous items inside a chain
  // run in parallel with the prior item; after-previous awaits.
  const autoChains = [];
  const clickClusters = [];
  let i = 0;
  while (i < actions.length) {
    const a = actions[i];
    const followers = [];
    let j = i + 1;
    while (j < actions.length && (actions[j].trigger === 'after-previous' || actions[j].trigger === 'with-previous')) {
      followers.push(j);
      j++;
    }
    if (a.trigger === 'auto') {
      autoChains.push([i, ...followers]);
    } else if (a.trigger === 'click') {
      clickClusters.push([i, ...followers]);
    }
    i = j === i + 1 && a.trigger !== 'auto' && a.trigger !== 'click' ? i + 1 : j;
  }

  async function playChain(chain) {
    let parallel = [playOne(actions[chain[0]])];
    for (let k = 1; k < chain.length && !slidePreviewAbort; k++) {
      const a = actions[chain[k]];
      if (a.trigger === 'with-previous') {
        parallel.push(playOne(a));
      } else {
        await Promise.all(parallel);
        parallel = [playOne(a)];
      }
    }
    await Promise.all(parallel);
  }

  // Auto chains play in parallel.
  await Promise.all(autoChains.map(c => playChain(c)));

  // Click clusters play sequentially with a fixed gap.
  for (const cluster of clickClusters) {
    if (slidePreviewAbort) break;
    await new Promise(r => setTimeout(r, 700));
    if (slidePreviewAbort) break;
    await playChain(cluster);
  }

  // When aborted (e.g. user switched slides), skip the 400ms tail — the
  // caller is about to repaint and waits on slidePreviewDone, so making it
  // wait an extra ~half-second feels sluggish.
  const tail = slidePreviewAbort ? 0 : 400;
  setTimeout(() => {
    slidePreviewActive = false;
    slidePreviewAbort  = false;
    $('btn-play').style.display = '';
    $('btn-stop').style.display = 'none';
    renderCanvas();
    if (resolveDone) resolveDone();
    slidePreviewDone = null;
  }, tail);
}

// syncInspectorGeom updates the x/y/w/h inputs in place without rebuilding the
// inspector DOM. Called during drag/resize so the numbers track the canvas
// without stealing focus from any input the user happens to be typing in
// (rare, but cheap insurance — the wholesale renderInspector() it replaces
// detached the focused input on every mousemove).
function syncInspectorGeom(el) {
  const p = visiblePos(el), s = visibleSize(el);
  const set = (id, v) => {
    const n = $(id);
    if (n && document.activeElement !== n) n.value = String(v);
  };
  set('i-x', p.x);
  set('i-y', p.y);
  set('i-w', s.w);
  set('i-h', s.h);
  set('i-rot', (el.transform && el.transform.rotate) || 0);
}

function wireElementInspector(el) {
  // Name is a display label. Update it live in the action lists (and the
  // element's canvas tooltip) but DON'T renderInspector — that rebuilds the
  // inspector DOM and would yank focus out of the field mid-typing.
  const nameInput = $('i-el-name');
  if (nameInput) nameInput.oninput = () => {
    const v = nameInput.value.trim();
    if (v) el.name = v; else delete el.name;
    const node = document.querySelector('#canvas-scaler .el[data-id="' + (window.CSS && CSS.escape ? CSS.escape(el.id) : el.id) + '"]');
    if (node) node.title = el.name || '';
    markDirty();
    if (window.Timeline) Timeline.scheduleRender(); // row labels use the name
  };
  // Numeric geometry fields: per keystroke only the edited element's node is
  // restyled (patchInspectorGeometry); the full rebuild that re-runs every
  // heavy content renderer waits for change/blur.
  const num = (id, set) => {
    const n = $(id);
    if (!n) return;
    n.oninput = () => { set(parseFloat(n.value) || 0); markDirty(); patchInspectorGeometry(el); };
    n.onchange = () => renderCanvas();
  };
  // X/Y/W/H edit the element's *base* position/size. Init actions are
  // edited from the Init actions section below — the canvas reflects
  // their effect, but the base values stay independently editable up here.
  num('i-x',  v => el.position.x = v);
  num('i-y',  v => el.position.y = v);
  // W/H honour the lock-ratio flag: editing one input scales the other so the
  // base ratio is preserved. The ratio is captured BEFORE applying the new value.
  // W and H inputs intentionally avoid renderInspector() — that path rebuilds
  // the inspector DOM on every keystroke and yanks focus out of the input
  // mid-typing, so the user could only enter one digit at a time. We update
  // just the *partner* field's .value when lockRatio scales it.
  if ($('i-w')) {
    $('i-w').oninput = () => {
      const newW = parseFloat($('i-w').value) || 0;
      if (el.lockRatio && el.size.w > 0 && el.size.h > 0 && newW > 0) {
        const ratio = el.size.w / el.size.h;
        el.size.h = Math.max(1, Math.round(newW / ratio));
        const hN = $('i-h');
        if (hN && document.activeElement !== hN) hN.value = String(el.size.h);
      }
      el.size.w = newW;
      markDirty(); patchInspectorGeometry(el);
    };
    $('i-w').onchange = () => renderCanvas();
  }
  if ($('i-h')) {
    $('i-h').oninput = () => {
      const newH = parseFloat($('i-h').value) || 0;
      if (el.lockRatio && el.size.w > 0 && el.size.h > 0 && newH > 0) {
        const ratio = el.size.w / el.size.h;
        el.size.w = Math.max(1, Math.round(newH * ratio));
        const wN = $('i-w');
        if (wN && document.activeElement !== wN) wN.value = String(el.size.w);
      }
      el.size.h = newH;
      markDirty(); patchInspectorGeometry(el);
    };
    $('i-h').onchange = () => renderCanvas();
  }
  if ($('i-lock-ratio')) {
    $('i-lock-ratio').onchange = () => {
      el.lockRatio = $('i-lock-ratio').checked;
      markDirty();
    };
  }
  if ($('i-lock-pos')) {
    $('i-lock-pos').onchange = () => {
      el.lockPosition = $('i-lock-pos').checked;
      markDirty();
    };
  }
  num('i-sx', v => { el.transform.scale.x = v; });
  num('i-sy', v => { el.transform.scale.y = v; });
  num('i-rot',v => el.transform.rotate = v);
  num('i-skx',v => el.transform.skew.x = v);
  num('i-sky',v => el.transform.skew.y = v);
  num('i-z',  v => el.z = v);

  if ($('i-op')) {
    $('i-op').oninput = (e) => {
      el.opacity = parseFloat(e.target.value);
      e.target.previousElementSibling.textContent = `Opacity (${Math.round(el.opacity * 100)}%)`;
      markDirty();
      patchInspectorGeometry(el);
    };
    $('i-op').onchange = () => renderCanvas();
  }

  // Align/Padding controls are absent for lines (1-D) — guard their wiring.
  if ($('i-h-grp')) $('i-h-grp').querySelectorAll('button').forEach(b => b.onclick = () => {
    el.align.h = b.dataset.v; markDirty(); renderCanvas(); renderInspector();
  });
  if ($('i-v-grp')) $('i-v-grp').querySelectorAll('button').forEach(b => b.onclick = () => {
    el.align.v = b.dataset.v; markDirty(); renderCanvas(); renderInspector();
  });

  // Padding (4 sides). When the user ticks "Link all sides" the side they
  // type into propagates to the other three; we update partner inputs' .value
  // directly so focus stays in the input that's being typed (mirrors the W/H
  // fix — never call renderInspector() during oninput).
  const padIDs = { top: 'i-pt', right: 'i-pr', bottom: 'i-pb', left: 'i-pl' };
  function writePadding(side, raw) {
    const v = Math.max(0, Math.round(parseFloat(raw) || 0));
    if (!el.padding) el.padding = {};
    if ($('i-pad-link') && $('i-pad-link').checked) {
      el.padding.top = v; el.padding.right = v; el.padding.bottom = v; el.padding.left = v;
      for (const [s, id] of Object.entries(padIDs)) {
        if (s === side) continue;
        const n = $(id);
        if (n && document.activeElement !== n) n.value = String(v);
      }
    } else {
      el.padding[side] = v;
    }
    // Drop the field entirely when all sides are 0 — keeps slide JSON clean.
    const p = el.padding;
    if (!p.top && !p.right && !p.bottom && !p.left) delete el.padding;
    markDirty(); patchInspectorGeometry(el);
  }
  for (const [side, id] of Object.entries(padIDs)) {
    if (!$(id)) continue;
    $(id).oninput = () => writePadding(side, $(id).value);
    $(id).onchange = () => renderCanvas();
  }

  if ($('i-css')) {
    $('i-css').oninput = () => {
      const v = $('i-css').value;
      if (v) el.customCSS = v; else delete el.customCSS;
      markDirty(); renderCanvas();
    };
  }

  // Click action: dropdown + (for "goto") a target-slide picker. Changing
  // the kind rewrites el.clickAction wholesale so we never leave stale
  // sub-fields (e.g. a slideId hanging around after switching to "next").
  if ($('i-clickact-kind')) {
    const kindSel   = $('i-clickact-kind');
    const targetSel = $('i-clickact-target');
    const gotoRow   = $('i-clickact-goto-row');
    const askRow    = $('i-clickact-ask-row');
    const fieldsTa  = $('i-clickact-fields');
    const rememberCb = $('i-clickact-remember');
    const writeClickAction = () => {
      const kind = kindSel.value;
      const prevElse = el.clickAction && el.clickAction.else;
      if (!kind) {
        delete el.clickAction;
      } else if (kind === 'goto') {
        const slideId = targetSel ? (targetSel.value || '') : '';
        const idx = slideId ? ((state.slideIDs || []).indexOf(slideId) + 1) : 0;
        el.clickAction = { kind: 'goto', slideId, slideIndex: idx > 0 ? idx : 0 };
      } else if (kind === 'ask') {
        el.clickAction = { kind: 'ask', fields: parseAskFields(fieldsTa.value) };
        if (rememberCb.checked) el.clickAction.remember = true;
      } else if (kind === 'toggle') {
        el.clickAction = { kind: 'toggle', var: $('i-clickact-var').value.trim() };
        if ($('i-clickact-value').value) el.clickAction.value = $('i-clickact-value').value;
        if ($('i-clickact-toggle-remember').checked) el.clickAction.remember = true;
      } else {
        el.clickAction = { kind };
      }
      if (el.clickAction) {
        const cond = $('i-clickact-onlyif').value.trim();
        if (cond) el.clickAction.onlyIf = cond;
        // An unfinished JSON text keeps the stored action.
        const other = $('i-clickact-else').value.trim();
        if (other) { try { el.clickAction.else = JSON.parse(other); } catch { if (prevElse) el.clickAction.else = prevElse; } }
      }
      markDirty(); renderCanvas();
    };
    kindSel.onchange = () => {
      if (gotoRow) gotoRow.style.display = (kindSel.value === 'goto') ? '' : 'none';
      if (askRow) askRow.style.display = (kindSel.value === 'ask') ? '' : 'none';
      $('i-clickact-toggle-row').style.display = (kindSel.value === 'toggle') ? '' : 'none';
      $('i-clickact-cond-row').style.display = kindSel.value ? '' : 'none';
      writeClickAction();
    };
    $('i-clickact-onlyif').oninput = writeClickAction;
    $('i-clickact-else').oninput = writeClickAction;
    $('i-clickact-var').oninput = writeClickAction;
    $('i-clickact-value').oninput = writeClickAction;
    $('i-clickact-toggle-remember').onchange = writeClickAction;
    if (targetSel) targetSel.onchange = writeClickAction;
    if (fieldsTa) fieldsTa.oninput = writeClickAction;
    if (rememberCb) rememberCb.onchange = writeClickAction;
  }

  // Animate this element: open the timeline, where the selected element has
  // a row to click into.
  const elAddAction = $('i-el-add-action');
  if (elAddAction) elAddAction.onclick = openTimeline;

  $('i-front').onclick = () => changeOrder('front');
  $('i-fwd').onclick = () => changeOrder('fwd');
  $('i-back').onclick = () => changeOrder('backwd');
  $('i-bottom').onclick = () => changeOrder('bottom');
  $('i-del').onclick = () => {
    removeElementsByID(new Set([el.id]));
    state.selectedIDs.delete(el.id);
    if (state.selectedElID === el.id) state.selectedElID = state.selectedIDs.size ? [...state.selectedIDs][0] : null;
    commitDirty(); renderCanvas(); renderInspector();
  };

  // type-specific
  el.content = el.content || {};
  switch (el.type) {
    case 'text': {
      const md = $('c-md');
      const fitMd = () => { md.style.height = 'auto'; md.style.height = md.scrollHeight + 'px'; };
      md.oninput = () => { el.content.markdown = md.value; fitMd(); markDirty(); renderElementRAF(el); };
      requestAnimationFrame(fitMd);
      $('c-plain').onchange = () => { el.content.isPlaintext = $('c-plain').checked; markDirty(); renderCanvas(); };
      if ($('c-ph')) $('c-ph').onchange = () => { el.content.placeholders = $('c-ph').checked; markDirty(); renderCanvas(); };
      wireFontSizeInput('c-fs', v => { el.content.fontSize = v; markDirty(); renderCanvas(); });
      wireColorPicker('c-col', val => { el.content.color = val; markDirty(); renderCanvas(); });
      wireFontFamilyPicker('c-ff', val => { el.content.fontFamily = val; markDirty(); renderCanvas(); });
      $('c-b').onclick = () => { el.content.bold = !el.content.bold; markDirty(); renderCanvas(); renderInspector(); };
      $('c-i').onclick = () => { el.content.italic = !el.content.italic; markDirty(); renderCanvas(); renderInspector(); };
      break;
    }
    case 'image':
    case 'gif':
      $('c-src').oninput = () => { el.content.src = stripAssetPrefix($('c-src').value); markDirty(); renderElementRAF(el); };
      $('c-browse').onclick = async () => {
        const picked = await openAssetPicker({ mode: 'pick', accept: 'image' });
        if (picked) {
          el.content.src = stripAssetPrefix(picked);
          $('c-src').value = el.content.src;
          commitDirty(); renderCanvas();
        }
      };
      $('c-upload').onchange = async () => {
        const f = $('c-upload').files[0];
        if (!f) return;
        const path = await uploadFile(f);
        if (path) {
          el.content.src = stripAssetPrefix(path);
          $('c-src').value = el.content.src;
          commitDirty(); renderCanvas();
        }
      };
      $('c-fit-contain').onclick = () => { el.content.fit = 'contain'; markDirty(); renderCanvas(); renderInspector(); };
      $('c-fit-cover').onclick = () => { el.content.fit = 'cover'; markDirty(); renderCanvas(); renderInspector(); };
      $('c-shape-rect').onclick    = () => { delete el.content.shape; markDirty(); renderCanvas(); renderInspector(); };
      $('c-shape-ellipse').onclick = () => { el.content.shape = 'ellipse'; markDirty(); renderCanvas(); renderInspector(); };
      break;
    case 'video':
      $('c-src').oninput = () => { el.content.src = stripAssetPrefix($('c-src').value); markDirty(); renderElementRAF(el); };
      $('c-browse').onclick = async () => {
        // Asset picker has no 'video' filter; show all so the user can pick.
        const picked = await openAssetPicker({ mode: 'pick' });
        if (picked) {
          el.content.src = stripAssetPrefix(picked);
          $('c-src').value = el.content.src;
          commitDirty(); renderCanvas();
        }
      };
      $('c-upload').onchange = async () => {
        const f = $('c-upload').files[0];
        if (!f) return;
        const path = await uploadFile(f);
        if (path) {
          el.content.src = stripAssetPrefix(path);
          $('c-src').value = el.content.src;
          commitDirty(); renderCanvas();
        }
      };
      $('c-poster').oninput = () => { el.content.poster = stripAssetPrefix($('c-poster').value); markDirty(); renderElementRAF(el); };
      $('c-poster-browse').onclick = async () => {
        const picked = await openAssetPicker({ mode: 'pick', accept: 'image' });
        if (picked) {
          el.content.poster = stripAssetPrefix(picked);
          $('c-poster').value = el.content.poster;
          commitDirty(); renderCanvas();
        }
      };
      $('c-fit-contain').onclick = () => { el.content.fit = 'contain'; markDirty(); renderCanvas(); renderInspector(); };
      $('c-fit-cover').onclick = () => { el.content.fit = 'cover'; markDirty(); renderCanvas(); renderInspector(); };
      $('c-controls').onchange = () => { el.content.controls = $('c-controls').checked; markDirty(); };
      $('c-autoplay').onchange = () => {
        el.content.autoplay = $('c-autoplay').checked;
        // Seed autoplayDelay from the visible input on first enable so the
        // default (500ms) is actually persisted rather than silently dropped.
        if (el.content.autoplay && el.content.autoplayDelay == null) {
          el.content.autoplayDelay = parseInt($('c-autoplay-delay').value, 10) || 0;
        }
        $('c-autoplay-delay-row').style.display = el.content.autoplay ? '' : 'none';
        markDirty();
      };
      $('c-autoplay-delay').oninput = () => {
        el.content.autoplayDelay = parseInt($('c-autoplay-delay').value, 10) || 0;
        markDirty();
      };
      $('c-loop').onchange     = () => { el.content.loop     = $('c-loop').checked;     markDirty(); };
      $('c-muted').onchange    = () => { el.content.muted    = $('c-muted').checked;    markDirty(); };
      break;
    case 'take': {
      const setSrc = path => {
        el.content.src = stripAssetPrefix(path);
        $('c-src').value = el.content.src;
        commitDirty(); renderCanvas(); fillTakeMarkers(el.content);
      };
      $('c-src').onchange = () => {
        el.content.src = stripAssetPrefix($('c-src').value);
        markDirty(); renderCanvas(); fillTakeMarkers(el.content);
      };
      $('c-browse').onclick = async () => {
        const picked = await openAssetPicker({ mode: 'pick' });
        if (picked) setSrc(picked);
      };
      $('c-upload').onchange = async () => {
        const f = $('c-upload').files[0];
        if (!f) return;
        const path = await uploadFile(f);
        if (path) setSrc(path);
      };
      // Time fields re-render the poster on change, not per keystroke: each
      // value is a server round trip and half-typed labels don't resolve.
      const timeField = (id, key) => {
        $(id).onchange = () => {
          const v = $(id).value.trim();
          if (v) el.content[key] = v; else delete el.content[key];
          markDirty(); renderCanvas();
        };
      };
      timeField('c-start-at', 'startAt');
      timeField('c-stop-at', 'stopAt');
      timeField('c-poster', 'poster');
      // Picking a marker fills its label into the field next to it.
      for (const id of ['c-start-at', 'c-stop-at', 'c-poster']) {
        $(id + '-marker').onchange = () => {
          const v = $(id + '-marker').value;
          $(id + '-marker').value = '';
          if (!v) return;
          $(id).value = v;
          $(id).onchange();
          checkTakeTimes();
        };
        $(id).addEventListener('input', checkTakeTimes);
      }
      fillTakeMarkers(el.content);
      $('c-speed').onchange = () => {
        const v = parseFloat($('c-speed').value);
        if (v > 0 && v !== 1) el.content.speed = v; else delete el.content.speed;
        markDirty();
      };
      $('c-idle').onchange = () => {
        const v = parseFloat($('c-idle').value);
        if (v > 0) el.content.idleTimeLimit = v; else delete el.content.idleTimeLimit;
        markDirty(); renderCanvas();
        fillTakeMarkers(el.content); // marker times shift with the pause cap
      };
      $('c-controls').onchange = () => {
        if ($('c-controls').checked) delete el.content.hideControls; else el.content.hideControls = true;
        markDirty();
      };
      $('c-take-fit').onclick = async () => {
        const btn = $('c-take-fit'), msg = $('c-take-fit-msg');
        btn.disabled = true;
        msg.textContent = 'measuring…';
        try {
          const h = await SlidesTake.fitHeight(el.content, el.size.w, assetDisplayURL(el.content.src));
          el.size.h = h;
          // Same as images fitted to their ratio: corner resizes keep it.
          el.lockRatio = true;
          commitDirty(); renderCanvas(); renderInspector();
        } catch (e) {
          if ($('c-take-fit-msg') === msg) msg.textContent = '⚠ ' + (e && e.message || e);
          btn.disabled = false;
        }
      };
      $('c-autoplay').onchange = () => {
        el.content.autoplay = $('c-autoplay').checked;
        // Seed autoplayDelay from the visible input, as for video.
        if (el.content.autoplay && el.content.autoplayDelay == null) {
          el.content.autoplayDelay = parseInt($('c-autoplay-delay').value, 10) || 0;
        }
        $('c-autoplay-delay-row').style.display = el.content.autoplay ? '' : 'none';
        markDirty();
      };
      $('c-autoplay-delay').oninput = () => {
        el.content.autoplayDelay = parseInt($('c-autoplay-delay').value, 10) || 0;
        markDirty();
      };
      $('c-loop').onchange = () => { el.content.loop = $('c-loop').checked; markDirty(); };
      break;
    }
    case 'audio':
      $('c-src').oninput = () => { el.content.src = stripAssetPrefix($('c-src').value); markDirty(); renderElementRAF(el); };
      $('c-browse').onclick = async () => {
        const picked = await openAssetPicker({ mode: 'pick' });
        if (picked) {
          el.content.src = stripAssetPrefix(picked);
          $('c-src').value = el.content.src;
          commitDirty(); renderCanvas();
        }
      };
      $('c-upload').onchange = async () => {
        const f = $('c-upload').files[0];
        if (!f) return;
        const path = await uploadFile(f);
        if (path) {
          el.content.src = stripAssetPrefix(path);
          $('c-src').value = el.content.src;
          commitDirty(); renderCanvas();
        }
      };
      $('c-display').onchange = () => {
        const m = $('c-display').value;
        el.content.display = m;
        // Drop legacy `hidden` so the new `display` field is authoritative.
        delete el.content.hidden;
        // Resize to a sensible default for the picked mode. Users can still
        // resize after; this just gets them to a usable starting shape.
        const sizes = { bar: [600, 80], button: [80, 80], icon: [60, 60], invisible: [60, 60] };
        const sz = sizes[m] || sizes.bar;
        el.size.w = sz[0];
        el.size.h = sz[1];
        $('c-controls-row').style.display = m === 'bar' ? '' : 'none';
        markDirty(); renderCanvas(); renderInspector();
      };
      $('c-controls').onchange = () => { el.content.controls = $('c-controls').checked; markDirty(); };
      $('c-autoplay').onchange = () => {
        el.content.autoplay = $('c-autoplay').checked;
        // Seed autoplayDelay from the visible input on first enable so the
        // default (500ms) is actually persisted rather than silently dropped.
        if (el.content.autoplay && el.content.autoplayDelay == null) {
          el.content.autoplayDelay = parseInt($('c-autoplay-delay').value, 10) || 0;
        }
        $('c-autoplay-delay-row').style.display = el.content.autoplay ? '' : 'none';
        markDirty();
      };
      $('c-autoplay-delay').oninput = () => {
        el.content.autoplayDelay = parseInt($('c-autoplay-delay').value, 10) || 0;
        markDirty();
      };
      $('c-loop').onchange     = () => { el.content.loop     = $('c-loop').checked;     markDirty(); };
      $('c-muted').onchange    = () => { el.content.muted    = $('c-muted').checked;    markDirty(); };
      $('c-restart').onchange  = () => { el.content.restart  = $('c-restart').checked;  markDirty(); };
      $('c-autoplay-var').oninput = () => {
        const v = $('c-autoplay-var').value.trim();
        if (v) el.content.autoplayVar = v; else delete el.content.autoplayVar;
        markDirty();
      };
      break;
    case 'tts': {
      // Populate voices on first paint and re-populate when the browser
      // loads them async (Chrome fires voiceschanged shortly after start).
      const sel = $('c-voice');
      const populate = () => {
        const voices = ('speechSynthesis' in window) ? (window.speechSynthesis.getVoices() || []) : [];
        // Preserve current selection across repopulate.
        const cur = el.content.voice || '';
        sel.innerHTML = '<option value="">(default)</option>' +
          voices.map(v => `<option value="${escAttr(v.name)}" ${v.name === cur ? 'selected' : ''}>${escAttr(v.name)} — ${escAttr(v.lang)}</option>`).join('');
      };
      populate();
      if ('speechSynthesis' in window && !window._ttsVoicesBoundEditor) {
        window._ttsVoicesBoundEditor = true;
        window.speechSynthesis.addEventListener?.('voiceschanged', () => {
          // Only repopulate if this inspector is still active.
          if (document.getElementById('c-voice') === sel) populate();
        });
      }
      $('c-text').oninput  = () => { el.content.text  = $('c-text').value;  markDirty(); };
      $('c-voice').onchange = () => {
        const v = $('c-voice').value;
        if (v) el.content.voice = v; else delete el.content.voice;
        markDirty();
      };
      $('c-lang').oninput   = () => {
        const v = $('c-lang').value.trim();
        if (v) el.content.lang = v; else delete el.content.lang;
        markDirty();
      };
      $('c-rate').oninput   = () => { el.content.rate   = parseFloat($('c-rate').value)   || 1; markDirty(); };
      $('c-pitch').oninput  = () => { el.content.pitch  = parseFloat($('c-pitch').value)  || 1; markDirty(); };
      $('c-volume').oninput = () => { el.content.volume = parseFloat($('c-volume').value) || 1; markDirty(); };
      $('c-display').onchange = () => {
        const m = $('c-display').value;
        el.content.display = m;
        const sizes = { button: [80, 80], icon: [60, 60], invisible: [60, 60] };
        const sz = sizes[m] || sizes.button;
        el.size.w = sz[0];
        el.size.h = sz[1];
        markDirty(); renderCanvas(); renderInspector();
      };
      $('c-autoplay').onchange = () => {
        el.content.autoplay = $('c-autoplay').checked;
        if (el.content.autoplay && el.content.autoplayDelay == null) {
          el.content.autoplayDelay = parseInt($('c-autoplay-delay').value, 10) || 0;
        }
        $('c-autoplay-delay-row').style.display = el.content.autoplay ? '' : 'none';
        markDirty();
      };
      $('c-autoplay-delay').oninput = () => {
        el.content.autoplayDelay = parseInt($('c-autoplay-delay').value, 10) || 0;
        markDirty();
      };
      $('c-loop').onchange = () => { el.content.loop = $('c-loop').checked; markDirty(); };
      $('c-tts-preview').onclick = () => {
        if (!('speechSynthesis' in window)) return;
        const text = (el.content.text || '').trim();
        if (!text) return;
        window.speechSynthesis.cancel();
        const u = new SpeechSynthesisUtterance(text);
        const voices = window.speechSynthesis.getVoices() || [];
        if (el.content.voice) {
          const v = voices.find(v => v.name === el.content.voice);
          if (v) u.voice = v;
        }
        if (el.content.lang)   u.lang   = el.content.lang;
        if (el.content.rate)   u.rate   = el.content.rate;
        if (el.content.pitch)  u.pitch  = el.content.pitch;
        if (el.content.volume) u.volume = el.content.volume;
        window.speechSynthesis.speak(u);
      };
      $('c-tts-stop').onclick = () => {
        if ('speechSynthesis' in window) window.speechSynthesis.cancel();
      };
      break;
    }
    case 'shape':
      // Shape switcher: seed line endpoints from the current box diagonal when
      // switching to "line"; otherwise just set the variant.
      $('c-shape-sel').onchange = () => {
        const next = $('c-shape-sel').value;
        if (next === 'line' && el.content.shape !== 'line') {
          const p = el.position, s = el.size;
          initLineContent(el, { x: p.x, y: p.y + s.h / 2 }, { x: p.x + s.w, y: p.y + s.h / 2 });
        } else {
          el.content.shape = next;
          if (next !== 'line') el.lockRatio = true;
        }
        markDirty(); renderCanvas(); renderInspector();
      };
      if (el.content.shape === 'line') {
        wireColorPicker('c-stroke', val => { el.content.stroke = val; markDirty(); renderCanvas(); });
        const setEnd = (which, axis, id) => {
          $(id).oninput = () => {
            const v = parseFloat($(id).value) || 0;
            if (!el.content[which]) el.content[which] = { x: 0, y: 0 };
            el.content[which][axis] = v;
            delete el.content[which].bind;   // manual edit detaches this end
            recomputeLineBox(el);
            markDirty(); renderCanvas();
          };
        };
        setEnd('from', 'x', 'c-x1'); setEnd('from', 'y', 'c-y1');
        setEnd('to',   'x', 'c-x2'); setEnd('to',   'y', 'c-y2');
        $('c-sw').oninput = () => { el.content.strokeWidth = parseInt($('c-sw').value, 10) || 1; recomputeLineBox(el); markDirty(); renderElementRAF(el); };
        $('c-arrow-start').onchange = () => { el.content.startArrow = $('c-arrow-start').checked; recomputeLineBox(el); markDirty(); renderCanvas(); };
        $('c-arrow-end').onchange   = () => { el.content.endArrow   = $('c-arrow-end').checked;   recomputeLineBox(el); markDirty(); renderCanvas(); };
        break;
      }
      wireColorPicker('c-fill', val => { el.content.fill = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-stroke', val => { el.content.stroke = val; markDirty(); renderCanvas(); });
      $('c-sw').oninput = () => { el.content.strokeWidth = parseInt($('c-sw').value, 10) || 0; markDirty(); renderElementRAF(el); };
      $('c-rad').oninput = () => { el.content.radius = parseInt($('c-rad').value, 10) || 0; markDirty(); renderElementRAF(el); };
      // Image fill: empty input drops the field entirely so the shape falls
      // back to its solid Fill color. Fit toggle is hidden until there's an
      // image to apply it to.
      $('c-img').oninput = () => {
        const v = stripAssetPrefix($('c-img').value);
        if (v) el.content.image = v; else delete el.content.image;
        $('c-img-fit-row').style.display = el.content.image ? 'block' : 'none';
        $('c-img-clear').disabled = !el.content.image;
        markDirty(); renderCanvas();
      };
      $('c-img-browse').onclick = async () => {
        const picked = await openAssetPicker({ mode: 'pick', accept: 'image' });
        if (picked) {
          el.content.image = stripAssetPrefix(picked);
          $('c-img').value = el.content.image;
          $('c-img-fit-row').style.display = 'block';
          $('c-img-clear').disabled = false;
          commitDirty(); renderCanvas();
        }
      };
      $('c-img-upload').onchange = async () => {
        const f = $('c-img-upload').files[0];
        if (!f) return;
        const path = await uploadFile(f);
        if (path) {
          el.content.image = stripAssetPrefix(path);
          $('c-img').value = el.content.image;
          $('c-img-fit-row').style.display = 'block';
          $('c-img-clear').disabled = false;
          commitDirty(); renderCanvas();
        }
      };
      $('c-img-clear').onclick = () => {
        delete el.content.image;
        delete el.content.imageFit;
        $('c-img').value = '';
        $('c-img-fit-row').style.display = 'none';
        $('c-img-clear').disabled = true;
        markDirty(); renderCanvas();
      };
      $('c-img-fit-cover').onclick   = () => { delete el.content.imageFit; markDirty(); renderCanvas(); renderInspector(); };
      $('c-img-fit-contain').onclick = () => { el.content.imageFit = 'contain'; markDirty(); renderCanvas(); renderInspector(); };
      break;
    case 'code':
      $('c-lang').oninput = () => { el.content.language = $('c-lang').value; markDirty(); renderElementRAF(el); };
      wireColorPicker('c-bg', val => { el.content.background = val; markDirty(); renderCanvas(); });
      wireFontSizeInput('c-fs', v => { el.content.fontSize = v; markDirty(); renderCanvas(); });
      wireFontFamilyPicker('c-ff', val => { el.content.fontFamily = val; markDirty(); renderCanvas(); });
      $('c-theme').onchange = () => {
        const v = $('c-theme').value;
        if (v) el.content.theme = v; else delete el.content.theme;
        markDirty(); renderCanvas();
      };
      wireSelectArrows('c-theme', 'c-theme-prev', 'c-theme-next');
      $('c-edit').onchange = () => { el.content.editable = $('c-edit').checked; markDirty(); renderCanvas(); };
      $('c-copy').onchange = () => { el.content.copy = $('c-copy').checked; markDirty(); renderCanvas(); };
      if ($('c-ph')) $('c-ph').onchange = () => { el.content.placeholders = $('c-ph').checked; markDirty(); renderCanvas(); };
      $('c-scroll-end').onchange = () => { el.content.scrollToEnd = $('c-scroll-end').checked; markDirty(); renderCanvas(); };
      $('c-hide-scroll-y').onchange = () => { el.content.hideScrollbarY = $('c-hide-scroll-y').checked; markDirty(); renderCanvas(); };
      $('c-hide-scroll-x').onchange = () => { el.content.hideScrollbarX = $('c-hide-scroll-x').checked; markDirty(); renderCanvas(); };
      $('c-src').oninput = () => { el.content.source = $('c-src').value; markDirty(); renderElementRAF(el); };
      $('c-dyn').onchange = () => {
        el.content.dynamic = $('c-dyn').checked;
        $('c-dyn-opts').style.display = el.content.dynamic ? 'block' : 'none';
        $('c-src-opt').style.display = el.content.dynamic ? 'none' : 'block';
        markDirty(); renderCanvas();
      };
      $('c-file').oninput = () => { el.content.file = $('c-file').value; markDirty(); renderElementRAF(el); };
      $('c-file-browse').onclick = async () => {
        // In tmp/context mode the path is relative to a terminal run's tmp dir
        // or a named context dir, so browse those listings instead of assets/.
        // Context takes precedence over a terminal binding (mirrors the render
        // side). Picks come back as bare relative paths — no asset prefix.
        let source = null;
        const slideID = state.currentSlide && state.currentSlide.id;
        if (el.content.fromContext) {
          const ctx = el.content.fromContext;
          source = tmpFileSource(() => api.contextFiles(ctx), `context “${ctx}”`);
        } else if (el.content.fromTerminalId && slideID) {
          const tid = el.content.fromTerminalId;
          source = tmpFileSource(() => api.terminalFiles(slideID, tid), 'the terminal run');
        }
        const picked = await openAssetPicker(source ? { mode: 'pick', source } : { mode: 'pick' });
        if (picked) {
          el.content.file = source ? picked : stripAssetPrefix(picked);
          $('c-file').value = el.content.file;
          commitDirty(); renderCanvas();
        }
      };
      $('c-from-term-id').onchange = () => {
        const v = $('c-from-term-id').value;
        if (v) el.content.fromTerminalId = v; else delete el.content.fromTerminalId;
        markDirty(); renderCanvas(); renderInspector();
      };
      $('c-from-context').oninput = () => {
        const v = $('c-from-context').value.trim();
        if (v) el.content.fromContext = v; else delete el.content.fromContext;
        markDirty(); renderCanvas();
      };
      $('c-from-context').onchange = () => { renderInspector(); };
      $('c-start').oninput = () => { el.content.startLine = parseInt($('c-start').value, 10) || 1; markDirty(); renderElementRAF(el); };
      $('c-lines').oninput = () => { el.content.lines = parseInt($('c-lines').value, 10) || 0; markDirty(); renderElementRAF(el); };
      $('c-savefile').oninput = () => { el.content.saveFile = $('c-savefile').value; markDirty(); };
      $('c-save-go').onclick = async () => {
        const status = $('c-save-status');
        const path = (el.content.saveFile || '').trim();
        if (!path) { status.textContent = 'Set a file path first.'; status.style.color = '#a88'; return; }
        status.textContent = 'Saving…'; status.style.color = '#888';
        try {
          const r = await af('/api/code/save', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ path, content: el.content.source || '' }),
          });
          if (!r.ok) throw new Error(await r.text());
          status.textContent = `Saved ${path}`; status.style.color = '#8a8';
        } catch (e) {
          status.textContent = 'Save failed: ' + e.message; status.style.color = '#a88';
        }
      };
      break;
    case 'embed':
      $('c-html').oninput = () => { el.content.html = $('c-html').value; markDirty(); renderElementRAF(el); };
      break;
    case 'iframe':
      $('c-url').oninput = () => { el.content.url = $('c-url').value; markDirty(); renderElementRAF(el); };
      $('c-renderas').onchange = () => { el.content.renderAs = $('c-renderas').value; markDirty(); renderCanvas(); };
      $('c-iframetype').oninput = () => { el.content.type = $('c-iframetype').value; markDirty(); renderElementRAF(el); };
      $('c-sandbox').oninput = () => { el.content.sandbox = $('c-sandbox').value; markDirty(); renderElementRAF(el); };
      $('c-allowfs').onchange = () => { el.content.allowFullscreen = $('c-allowfs').checked; markDirty(); renderCanvas(); };
      $('c-refpol').onchange = () => { el.content.referrerPolicy = $('c-refpol').value; markDirty(); renderCanvas(); };
      break;
    case 'math':
      $('c-latex').oninput = () => { el.content.latex = $('c-latex').value; markDirty(); renderElementRAF(el); };
      $('c-display').onchange = () => { el.content.displayMode = $('c-display').checked; markDirty(); renderCanvas(); };
      wireFontSizeInput('c-fs', v => { el.content.fontSize = v; markDirty(); renderCanvas(); });
      wireColorPicker('c-col', val => { el.content.color = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-bg', val => { el.content.background = val; markDirty(); renderCanvas(); });
      break;
    case 'mermaid':
      $('c-src').oninput = () => { el.content.source = $('c-src').value; markDirty(); renderElementRAF(el); };
      for (const [id, key] of [['c-theme', 'theme'], ['c-look', 'look'], ['c-layout', 'layout']]) {
        $(id).onchange = () => {
          const v = $(id).value;
          if (v) el.content[key] = v; else delete el.content[key];
          markDirty(); renderCanvas();
        };
      }
      wireColorPicker('c-bg', val => { el.content.background = val; markDirty(); renderCanvas(); });
      break;
    case 'qrcode':
      $('c-text').oninput = () => { el.content.text = $('c-text').value; markDirty(); renderElementRAF(el); };
      $('c-ec').onchange = () => { el.content.errorCorrection = $('c-ec').value; markDirty(); renderCanvas(); };
      $('c-margin').oninput = () => {
        const v = parseInt($('c-margin').value, 10);
        el.content.margin = Number.isFinite(v) && v >= 0 ? v : 1;
        markDirty(); renderCanvas();
      };
      wireColorPicker('c-bg', val => { el.content.background = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-fg', val => { el.content.foreground = val; markDirty(); renderCanvas(); });
      break;
    case 'url':
      $('c-url').oninput = () => { el.content.url = $('c-url').value; markDirty(); renderElementRAF(el); };
      $('c-text').oninput = () => { el.content.text = $('c-text').value; markDirty(); renderElementRAF(el); };
      wireFontSizeInput('c-fs', v => { el.content.fontSize = v; markDirty(); renderCanvas(); });
      wireColorPicker('c-col', val => { el.content.color = val; markDirty(); renderCanvas(); });
      wireFontFamilyPicker('c-ff', val => { el.content.fontFamily = val; markDirty(); renderCanvas(); });
      $('c-b').onclick = () => { el.content.bold = !el.content.bold; markDirty(); renderCanvas(); renderInspector(); };
      $('c-i').onclick = () => { el.content.italic = !el.content.italic; markDirty(); renderCanvas(); renderInspector(); };
      break;
    case 'input':
      $('c-var').oninput = () => { el.content.var = $('c-var').value.trim(); markDirty(); renderElementRAF(el); };
      $('c-value').oninput = () => { el.content.value = $('c-value').value; markDirty(); renderElementRAF(el); };
      $('c-ph').oninput = () => { el.content.placeholder = $('c-ph').value; markDirty(); renderElementRAF(el); };
      $('c-remember').onchange = () => { el.content.remember = $('c-remember').checked; markDirty(); };
      wireFontSizeInput('c-fs', v => { el.content.fontSize = v; markDirty(); renderCanvas(); });
      wireColorPicker('c-col', val => { el.content.color = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-bg', val => { el.content.background = val; markDirty(); renderCanvas(); });
      break;
    case 'terminal':
      $('c-cmd').oninput = () => { el.content.command = $('c-cmd').value; markDirty(); renderElementRAF(el); };
      $('c-prepare').oninput = () => { el.content.prepare = $('c-prepare').value; markDirty(); };
      $('c-cleanup').oninput = () => { el.content.cleanup = $('c-cleanup').value; markDirty(); };
      $('c-cwd').oninput = () => { el.content.cwd = $('c-cwd').value; markDirty(); renderElementRAF(el); };
      $('c-prompt').oninput = () => { el.content.prompt = $('c-prompt').value; markDirty(); renderElementRAF(el); };
      $('c-auto').onchange = () => { el.content.autoRun = $('c-auto').checked; markDirty(); };
      $('c-hide-run').onchange = () => {
        if ($('c-hide-run').checked) el.content.hideRunButton = true; else delete el.content.hideRunButton;
        markDirty(); renderCanvas();
      };
      $('c-hide').onchange = () => { el.content.hideCommand = $('c-hide').checked; markDirty(); renderCanvas(); };
      $('c-show-exit').onchange = () => { el.content.showExitCode = $('c-show-exit').checked; markDirty(); };
      $('c-hide-scroll-y').onchange = () => { el.content.hideScrollbarY = $('c-hide-scroll-y').checked; markDirty(); renderCanvas(); };
      $('c-hide-scroll-x').onchange = () => { el.content.hideScrollbarX = $('c-hide-scroll-x').checked; markDirty(); renderCanvas(); };
      $('c-usetmp').onchange = () => { el.content.useTmp = $('c-usetmp').checked; markDirty(); renderCanvas(); };
      if ($('c-ph')) $('c-ph').onchange = () => { el.content.placeholders = $('c-ph').checked; markDirty(); renderCanvas(); };
      $('c-tmpctx').oninput = () => { el.content.context = $('c-tmpctx').value.trim(); markDirty(); renderElementRAF(el); };
      $('c-capture').oninput = () => {
        const caps = parseCaptures($('c-capture').value);
        if (caps.length) el.content.capture = caps; else delete el.content.capture;
        markDirty();
      };
      $('c-runh-grp').querySelectorAll('button').forEach(b => b.onclick = () => {
        el.content.runButtonH = b.dataset.v; markDirty(); renderCanvas(); renderInspector();
      });
      $('c-runv-grp').querySelectorAll('button').forEach(b => b.onclick = () => {
        if (b.dataset.v === 'bottom') el.content.runButtonV = 'bottom'; else delete el.content.runButtonV;
        markDirty(); renderCanvas(); renderInspector();
      });
      wireFontSizeInput('c-runfs', v => { el.content.runFontSize = v; markDirty(); renderCanvas(); });
      wireFontFamilyPicker('c-runff', val => { el.content.runFontFamily = val; markDirty(); renderCanvas(); });
      wireFontSizeInput('c-fs', v => { el.content.fontSize = v; markDirty(); renderCanvas(); });
      wireFontFamilyPicker('c-ff', val => { el.content.fontFamily = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-bg', val => { el.content.background = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-col', val => { el.content.color = val; markDirty(); renderCanvas(); });
      $('c-usecode-id').onchange = () => { el.content.useCodeId = $('c-usecode-id').value; markDirty(); renderCanvas(); };
      $('c-cmdfrom-id').onchange = () => {
        el.content.commandFromCodeId = $('c-cmdfrom-id').value;
        markDirty(); renderCanvas(); renderInspector();
      };
      $('c-runoncode').onchange = () => {
        if ($('c-runoncode').checked) el.content.runButtonOnCode = true; else delete el.content.runButtonOnCode;
        markDirty(); renderCanvas();
      };
      $('c-tgtfile').oninput = () => { el.content.targetFile = $('c-tgtfile').value; markDirty(); renderElementRAF(el); };
      $('c-run').onclick = () => {
        const out = $('c-run-out');
        out.style.display = 'block';
        out.textContent = '';
        runTerminalCommand(el.content.command, el.content.cwd, {
          useTmp: !!el.content.useTmp,
          context: el.content.context || '',
          prepare: el.content.prepare || '',
          cleanup: el.content.cleanup || '',
          placeholders: !!el.content.placeholders,
          onLine: (line, stream) => {
            const span = document.createElement('div');
            if (stream === 'stderr') span.style.color = '#ff8888';
            span.textContent = line;
            out.appendChild(span);
            // One scroll per frame: lines arrive in bursts.
            if (!out._scrollQueued) {
              out._scrollQueued = true;
              requestAnimationFrame(() => { out._scrollQueued = false; out.scrollTop = out.scrollHeight; });
            }
          },
          onDone: code => {
            const span = document.createElement('div');
            span.style.color = code === 0 ? '#88ff88' : '#ff8888';
            span.textContent = `[exit ${code}]`;
            out.appendChild(span);
          },
          onError: err => {
            out.textContent += '\n[error] ' + err;
          },
        });
      };
      break;
    case 'chart': {
      const c = el.content;
      c.categories = Array.isArray(c.categories) ? c.categories : [];
      c.series = Array.isArray(c.series) ? c.series : [];
      c.yAxis = c.yAxis || {};
      c.xAxis = c.xAxis || {};
      c.legend = c.legend || {};
      c.style = c.style || {};
      const isScatter = c.type === 'scatter';
      const isPieish = c.type === 'pie' || c.type === 'doughnut';

      function ensureSeriesShape() {
        if (isScatter) {
          // Scatter: each series carries its own points list. Normalize.
          c.series.forEach(s => {
            if (!Array.isArray(s.points)) s.points = [];
            // Drop any leftover values when in scatter mode.
            delete s.values;
          });
        } else {
          // Categorical: pad/truncate values to category length, drop points.
          c.series.forEach(s => {
            if (!Array.isArray(s.values)) s.values = [];
            while (s.values.length < c.categories.length) s.values.push(0);
            s.values.length = c.categories.length;
            delete s.points;
          });
        }
      }
      function refresh() {
        ensureSeriesShape();
        markDirty();
        renderCanvas();
        renderInspector();
      }
      // Type change: convert data shape to match the new chart type so the
      // validator doesn't reject the slide on save.
      const onTypeChange = () => {
        const next = $('c-chart-type').value;
        const wasScatter = c.type === 'scatter';
        const goingScatter = next === 'scatter';
        c.type = next;
        if (goingScatter && !wasScatter) {
          // Convert categorical data to a single scatter series with X = index.
          const points = [];
          for (let i = 0; i < c.categories.length; i++) {
            const v = c.series[0] && c.series[0].values ? c.series[0].values[i] : 0;
            points.push({ x: i, y: typeof v === 'number' && isFinite(v) ? v : 0 });
          }
          c.series = [{ name: (c.series[0] && c.series[0].name) || 'Series 1', points }];
        } else if (!goingScatter && wasScatter) {
          // Convert scatter back to categorical: synthesize categories.
          const pts = (c.series[0] && c.series[0].points) || [];
          c.categories = pts.map((_, i) => 'P' + (i + 1));
          c.series = [{ name: (c.series[0] && c.series[0].name) || 'Series 1',
                        values: pts.map(p => typeof p.y === 'number' && isFinite(p.y) ? p.y : 0) }];
        }
        // Pie / doughnut take exactly one series. Trim and clamp negatives.
        if ((next === 'pie' || next === 'doughnut') && c.series.length > 1) {
          c.series = [c.series[0]];
        }
        if (next === 'pie' || next === 'doughnut') {
          const s0 = c.series[0];
          if (s0 && Array.isArray(s0.values)) {
            s0.values = s0.values.map(v => typeof v === 'number' && isFinite(v) ? Math.max(0, v) : 0);
          }
        }
        refresh();
      };
      $('c-chart-type').onchange = onTypeChange;
      $('c-chart-title').oninput = () => { c.title = $('c-chart-title').value; markDirty(); renderElementRAF(el); };
      $('c-chart-subtitle').oninput = () => { c.subtitle = $('c-chart-subtitle').value; markDirty(); renderElementRAF(el); };

      // Series-name inputs are common to both modes.
      document.querySelectorAll('input[data-ser-name-idx]').forEach(inp => {
        inp.oninput = () => {
          const s = parseInt(inp.getAttribute('data-ser-name-idx'), 10);
          if (c.series[s]) c.series[s].name = inp.value;
          markDirty(); renderCanvas();
        };
      });

      if (isScatter) {
        // Per-point inputs.
        document.querySelectorAll('input[data-pt-ser]').forEach(inp => {
          inp.oninput = () => {
            const s = parseInt(inp.getAttribute('data-pt-ser'), 10);
            const p = parseInt(inp.getAttribute('data-pt-idx'), 10);
            const axis = inp.getAttribute('data-pt-axis');
            const v = parseFloat(inp.value);
            if (!c.series[s]) return;
            if (!Array.isArray(c.series[s].points)) c.series[s].points = [];
            if (!c.series[s].points[p]) c.series[s].points[p] = { x: 0, y: 0 };
            c.series[s].points[p][axis] = isNaN(v) ? 0 : v;
            markDirty(); renderCanvas();
          };
        });
        // Add point per series.
        document.querySelectorAll('button[data-pt-add-ser]').forEach(btn => {
          btn.onclick = () => {
            const s = parseInt(btn.getAttribute('data-pt-add-ser'), 10);
            if (!c.series[s]) return;
            if (!Array.isArray(c.series[s].points)) c.series[s].points = [];
            const last = c.series[s].points[c.series[s].points.length - 1];
            const newX = last && typeof last.x === 'number' ? last.x + 1 : c.series[s].points.length;
            c.series[s].points.push({ x: newX, y: 0 });
            refresh();
          };
        });
        // Delete point.
        document.querySelectorAll('button[data-pt-del-ser]').forEach(btn => {
          btn.onclick = () => {
            const s = parseInt(btn.getAttribute('data-pt-del-ser'), 10);
            const p = parseInt(btn.getAttribute('data-pt-del-idx'), 10);
            if (c.series[s] && Array.isArray(c.series[s].points)) {
              c.series[s].points.splice(p, 1);
              refresh();
            }
          };
        });
        // +/- series for scatter.
        const addSer = $('c-chart-add-series');
        const delSer = $('c-chart-del-series');
        if (addSer) addSer.onclick = () => {
          c.series.push({ name: 'Series ' + (c.series.length + 1), points: [{ x: 0, y: 0 }] });
          refresh();
        };
        if (delSer) delSer.onclick = () => {
          if (c.series.length <= 1) return;
          c.series.pop();
          refresh();
        };
      } else {
        // Categorical data table.
        const tbl = $('c-chart-data');
        if (tbl) {
          tbl.querySelectorAll('input[data-cat-idx]').forEach(inp => {
            inp.oninput = () => {
              const i = parseInt(inp.getAttribute('data-cat-idx'), 10);
              c.categories[i] = inp.value;
              markDirty(); renderCanvas();
            };
          });
          tbl.querySelectorAll('input[data-ser-idx][data-row-idx]').forEach(inp => {
            inp.oninput = () => {
              const s = parseInt(inp.getAttribute('data-ser-idx'), 10);
              const r = parseInt(inp.getAttribute('data-row-idx'), 10);
              const v = parseFloat(inp.value);
              if (!c.series[s].values) c.series[s].values = [];
              c.series[s].values[r] = isNaN(v) ? 0 : v;
              markDirty(); renderCanvas();
            };
          });
        }
        const addRow = $('c-chart-add-row');
        const delRow = $('c-chart-del-row');
        const addSer = $('c-chart-add-series');
        const delSer = $('c-chart-del-series');
        const pasteCSV = $('c-chart-paste-csv');
        if (addRow) addRow.onclick = () => {
          const labelPrefix = isPieish ? 'Slice' : 'Row';
          c.categories.push(labelPrefix + ' ' + (c.categories.length + 1));
          c.series.forEach(s => { (s.values = s.values || []).push(0); });
          refresh();
        };
        if (delRow) delRow.onclick = () => {
          if (c.categories.length <= 1) return;
          c.categories.pop();
          c.series.forEach(s => { if (Array.isArray(s.values)) s.values.pop(); });
          refresh();
        };
        if (addSer) addSer.onclick = () => {
          const n = c.series.length + 1;
          c.series.push({ name: 'Series ' + n, values: c.categories.map(() => 0) });
          refresh();
        };
        if (delSer) delSer.onclick = () => {
          if (c.series.length <= 1) return;
          c.series.pop();
          refresh();
        };
        if (pasteCSV) pasteCSV.onclick = async () => {
          let text = '';
          try { text = await navigator.clipboard.readText(); }
          catch (e) {
            text = window.prompt('Paste CSV here (commas or tabs as separators, newlines between rows):') || '';
          }
          text = text.trim();
          if (!text) return;
          const sep = text.indexOf('\t') >= 0 ? '\t' : ',';
          const rows = text.split(/\r?\n/).map(r => r.split(sep));
          if (!rows.length) return;
          const firstHasText = rows[0].slice(1).some(v => v && isNaN(parseFloat(v)));
          let header = null;
          let body = rows;
          if (firstHasText) { header = rows[0]; body = rows.slice(1); }
          c.categories = [];
          c.series = [];
          const seriesCount = Math.max(0, (body[0] ? body[0].length - 1 : 0));
          for (let s = 0; s < seriesCount; s++) {
            c.series.push({ name: header ? (header[s + 1] || ('Series ' + (s + 1))) : ('Series ' + (s + 1)), values: [] });
          }
          for (const row of body) {
            if (!row.length) continue;
            c.categories.push(row[0] || '');
            for (let s = 0; s < seriesCount; s++) {
              const v = parseFloat(row[s + 1]);
              c.series[s].values.push(isNaN(v) ? 0 : v);
            }
          }
          refresh();
        };
      }

      // Axes
      $('c-chart-xlabel').oninput = () => { c.xAxis.label = $('c-chart-xlabel').value; markDirty(); renderElementRAF(el); };
      $('c-chart-ylabel').oninput = () => { c.yAxis.label = $('c-chart-ylabel').value; markDirty(); renderElementRAF(el); };
      $('c-chart-xgrid').onchange = () => { c.xAxis.grid = $('c-chart-xgrid').checked; markDirty(); renderCanvas(); };
      $('c-chart-ygrid').onchange = () => { c.yAxis.grid = $('c-chart-ygrid').checked; markDirty(); renderCanvas(); };
      $('c-chart-yfmt').onchange = () => {
        const v = $('c-chart-yfmt').value;
        if (v === '') delete c.yAxis.format; else c.yAxis.format = v;
        markDirty(); renderCanvas();
      };
      const setNumOrUndef = (key, val) => {
        const f = parseFloat(val);
        if (val === '' || isNaN(f)) delete c.yAxis[key];
        else c.yAxis[key] = f;
      };
      $('c-chart-ymin').oninput = () => { setNumOrUndef('min', $('c-chart-ymin').value); markDirty(); renderElementRAF(el); };
      $('c-chart-ymax').oninput = () => { setNumOrUndef('max', $('c-chart-ymax').value); markDirty(); renderElementRAF(el); };

      // Legend
      $('c-chart-legend-show').onchange = () => { c.legend.show = $('c-chart-legend-show').checked; markDirty(); renderCanvas(); };
      $('c-chart-legend-pos').onchange = () => { c.legend.position = $('c-chart-legend-pos').value; markDirty(); renderCanvas(); };

      // Style
      wireColorPicker('c-chart-bg', val => { c.style.background = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-chart-fg', val => { c.style.color = val; markDirty(); renderCanvas(); });
      wireFontSizeInput('c-chart-fs', v => { c.style.fontSize = v; markDirty(); renderCanvas(); });
      break;
    }
    case 'table': {
      const c = el.content;
      c.rows = Array.isArray(c.rows) ? c.rows : [];
      c.columns = Array.isArray(c.columns) ? c.columns : [];
      c.border = c.border || { color: '#cccccc', width: 0 };

      const colCount = () => c.columns.length || (c.rows[0]?.cells?.length || 0);
      const rowCount = () => c.rows.length;

      function makeCell() { return { markdown: '' }; }
      function setRowCount(n) {
        n = Math.max(1, Math.floor(n));
        const cc = colCount() || 1;
        while (c.rows.length < n) {
          const cells = [];
          for (let i = 0; i < cc; i++) cells.push(makeCell());
          c.rows.push({ cells });
        }
        if (c.rows.length > n) c.rows.length = n;
      }
      function setColCount(n) {
        n = Math.max(1, Math.floor(n));
        // Sync columns array.
        while (c.columns.length < n) c.columns.push({ width: null });
        if (c.columns.length > n) c.columns.length = n;
        // Sync each row's cells.
        for (const r of c.rows) {
          if (!Array.isArray(r.cells)) r.cells = [];
          while (r.cells.length < n) r.cells.push(makeCell());
          if (r.cells.length > n) r.cells.length = n;
        }
      }

      $('c-tbl-rows').oninput = () => {
        const v = parseInt($('c-tbl-rows').value, 10);
        if (!Number.isFinite(v) || v < 1) return;
        setRowCount(v);
        commitDirty(); renderCanvas(); renderInspector();
      };
      $('c-tbl-cols').oninput = () => {
        const v = parseInt($('c-tbl-cols').value, 10);
        if (!Number.isFinite(v) || v < 1) return;
        setColCount(v);
        commitDirty(); renderCanvas(); renderInspector();
      };
      $('c-tbl-add-row').onclick = () => { setRowCount(rowCount() + 1); commitDirty(); renderCanvas(); renderInspector(); };
      $('c-tbl-del-row').onclick = () => { setRowCount(Math.max(1, rowCount() - 1)); commitDirty(); renderCanvas(); renderInspector(); };
      $('c-tbl-add-col').onclick = () => { setColCount(colCount() + 1); commitDirty(); renderCanvas(); renderInspector(); };
      $('c-tbl-del-col').onclick = () => { setColCount(Math.max(1, colCount() - 1)); commitDirty(); renderCanvas(); renderInspector(); };

      $('c-tbl-hdr').onchange = () => { c.headerRow = $('c-tbl-hdr').checked; markDirty(); renderCanvas(); };
      wireColorPicker('c-tbl-bcol', val => { c.border.color = val; markDirty(); renderCanvas(); });
      $('c-tbl-bw').oninput = () => {
        const v = parseInt($('c-tbl-bw').value, 10);
        c.border.width = Number.isFinite(v) && v >= 0 ? v : 0;
        markDirty(); renderCanvas();
      };
      $('c-tbl-pad').oninput = () => {
        const v = parseInt($('c-tbl-pad').value, 10);
        c.cellPadding = Number.isFinite(v) && v >= 0 ? v : 0;
        markDirty(); renderCanvas();
      };
      wireFontSizeInput('c-tbl-fs', v => { c.fontSize = v; markDirty(); renderCanvas(); });
      wireFontFamilyPicker('c-tbl-ff', val => { c.fontFamily = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-tbl-col', val => { c.color = val; markDirty(); renderCanvas(); });

      // Per-row height inputs. Empty value clears the override (row reverts
      // to auto-fit). Wired with 'change' so we don't snapshot history on
      // every keystroke; canvas updates live via 'input'.
      const rowhGrid = $('c-tbl-rowh-grid');
      if (rowhGrid) {
        rowhGrid.querySelectorAll('input[data-rowh]').forEach(inp => {
          const ri = parseInt(inp.dataset.rowh, 10);
          const apply = () => {
            if (!c.rows[ri]) return;
            const raw = inp.value.trim();
            if (raw === '') {
              delete c.rows[ri].height;
            } else {
              const v = parseInt(raw, 10);
              if (Number.isFinite(v) && v > 0) c.rows[ri].height = v;
              else delete c.rows[ri].height;
            }
            markDirty(); renderCanvas();
          };
          inp.oninput = apply;
        });
      }

      // Per-column width inputs. Same shape as row heights.
      const colwGrid = $('c-tbl-colw-grid');
      if (colwGrid) {
        colwGrid.querySelectorAll('input[data-colw]').forEach(inp => {
          const ci = parseInt(inp.dataset.colw, 10);
          const apply = () => {
            // Ensure columns array is long enough to hold this index.
            while (c.columns.length <= ci) c.columns.push({});
            const raw = inp.value.trim();
            if (raw === '') {
              delete c.columns[ci].width;
            } else {
              const v = parseInt(raw, 10);
              if (Number.isFinite(v) && v > 0) c.columns[ci].width = v;
              else delete c.columns[ci].width;
            }
            markDirty(); renderCanvas();
          };
          inp.oninput = apply;
        });
      }
      break;
    }
    case 'container':
      el.content.background = el.content.background || {};
      if ($('c-shape-grp')) {
        $('c-shape-grp').querySelectorAll('button').forEach(b => b.onclick = () => {
          if (b.dataset.v === 'ellipse') el.content.shape = 'ellipse';
          else delete el.content.shape;
          markDirty(); renderCanvas(); renderInspector();
        });
      }
      wireColorPicker('c-bg-col', val => {
        el.content.background.color = val;
        if (!val && !el.content.background.image) delete el.content.background;
        markDirty(); renderCanvas();
      });
      if ($('c-bg-img')) {
        $('c-bg-img').oninput = () => {
          el.content.background = el.content.background || {};
          el.content.background.image = stripAssetPrefix($('c-bg-img').value);
          if (!el.content.background.image && !el.content.background.color) delete el.content.background;
          markDirty(); renderCanvas();
        };
      }
      if ($('c-bg-img-browse')) {
        $('c-bg-img-browse').onclick = async () => {
          const picked = await openAssetPicker({ mode: 'pick', accept: 'image' });
          if (picked) {
            el.content.background = el.content.background || {};
            el.content.background.image = stripAssetPrefix(picked);
            $('c-bg-img').value = el.content.background.image;
            commitDirty(); renderCanvas();
          }
        };
      }
      $('c-clip').onchange = () => {
        el.content.clipOverflow = $('c-clip').checked;
        markDirty(); renderCanvas();
      };
      break;
  }
}


// ---------- Add element ----------

function addElement(type, opts) {
  const sl = state.currentSlide;
  if (!sl) return;

  // Refuse forbidden nesting:
  //   - container/table inside another container
  //   - container/table inside a container cell
  let acc = findContainerCell(state.activeContainerCell);
  if (acc && (type === 'container' || type === 'table')) {
    state.activeContainerCell = null;
    acc = null;
  }
  let ac = findContainer(state.activeContainerID);
  if (ac && (type === 'container' || type === 'table')) {
    state.activeContainerID = null;
    ac = null;
  }

  // Determine owner array + content-frame size.
  let owner, frameW, frameH;
  if (acc) {
    owner = acc.elements;
    const rect = cellRectInCanvas(acc.tableEl.id, acc.row, acc.col);
    frameW = rect ? Math.round(rect.w) : 400;
    frameH = rect ? Math.round(rect.h) : 200;
  } else if (ac) {
    owner = containerChildren(ac);
    frameW = ac.size.w;
    frameH = ac.size.h;
  } else {
    owner = sl.elements;
    frameW = state.deck.canvas.width;
    frameH = state.deck.canvas.height;
  }

  const id = 'e' + Math.random().toString(36).slice(2, 8);
  let w = (type === 'shape' || type === 'qrcode') ? 320 : 800;
  let h = (type === 'shape' || type === 'qrcode') ? 320 : 200;
  if (type === 'image') { w = 512; h = 512; }                   // square placeholder
  if (type === 'container') { w = 800; h = 600; }
  if (type === 'input') { w = 600; h = 80; }
  if (type === 'video' || type === 'gif') { w = 960; h = 540; } // 16:9
  if (type === 'take') { w = 1200; h = 720; }                   // 80x24 terminal + player bar
  if (type === 'audio') { w = 80;  h = 80; }                    // round play/pause button
  if (type === 'tts')   { w = 80;  h = 80; }                    // round play button
  if (type === 'chart')   { w = 900; h = 600; }                 // give axes room
  // Tables fill their box (table height = 100%), so the box must be tall enough
  // for every row or the extra rows get clipped. Size to the row/column count;
  // the clamp below keeps it inside the canvas.
  if (type === 'table') {
    const tr = (opts && opts.rows) || 2;
    const tc = (opts && opts.cols) || 2;
    w = tc * 400;
    h = tr * 100;
  }
  if (w > frameW) w = Math.max(40, Math.floor(frameW * 0.8));
  if (h > frameH) h = Math.max(40, Math.floor(frameH * 0.8));
  const maxZ = owner.reduce((m, e) => Math.max(m, e.z || 0), 0);
  // Code and terminal read left-to-right top-to-bottom; centering them
  // inside the box is almost never what an author wants. Other element
  // types default to centered.
  const defaultAlign = (type === 'code' || type === 'terminal')
    ? { h: 'left', v: 'top' }
    : { h: 'center', v: 'middle' };
  const el = {
    id,
    type,
    position: { x: Math.round((frameW - w) / 2), y: Math.round((frameH - h) / 2) },
    size: { w, h },
    transform: { scale: { x: 1, y: 1 }, rotate: 0, skew: { x: 0, y: 0 } },
    align: defaultAlign,
    z: maxZ + 1,
    content: defaultContent(type),
  };
  // Shapes default to a locked w/h ratio so dragging a corner keeps them
  // square/proportional (the default shape is a 320×320 square). An explicit
  // shape variant from the toolbar quick-pick overrides the rect default.
  // Lines are the exception: they're 1-D (endpoints, no ratio) — see below.
  // QR codes are inherently square, so they also lock their ratio.
  if (type === 'shape') {
    if (opts && opts.shape) el.content.shape = opts.shape;
    if (el.content.shape === 'line') {
      const cx = frameW / 2, cy = frameH / 2;
      initLineContent(el, { x: cx - 200, y: cy }, { x: cx + 200, y: cy });
    } else {
      el.lockRatio = true;
    }
  }
  if (type === 'qrcode') {
    el.lockRatio = true;
  }
  // A size from the toolbar table picker overrides the 2×2 default.
  if (type === 'table' && opts && opts.rows && opts.cols) {
    el.content = makeTableContent(opts.rows, opts.cols);
  }
  owner.push(el);
  selectOnly(id);
  markDirty();
  renderCanvas();
  renderInspector();
}

function defaultContent(type) {
  switch (type) {
    case 'text':  return { markdown: 'Text', color: '#222' };
    case 'image': return { src: '', fit: 'contain' };
    case 'gif':   return { src: '', fit: 'contain' };
    case 'video': return { src: '', fit: 'contain', controls: true };
    case 'take':  return { src: '' };
    case 'audio': return { src: '', controls: true, display: 'button' };
    case 'tts':   return { text: 'Hello from this slide.', rate: 1, pitch: 1, volume: 1 };
    case 'shape': return { shape: 'rect', fill: '#3366ff', radius: 16 };
    case 'code':  return { language: 'go', source: 'fmt.Println("hello")' };
    case 'embed': return { html: '<h1 style="font-family:sans-serif">Embed</h1>' };
    case 'iframe': return { url: '', renderAs: 'iframe', allowFullscreen: true };
    case 'math':  return { latex: 'E = mc^2' };
    case 'url':   return { url: 'https://', text: 'Click here', color: '#0066cc' };
    case 'input': return { var: 'name', placeholder: 'Type here' };
    case 'terminal': return {
      command: 'echo hello && date',
      cwd: '',
      autoRun: false,
      runButtonH: 'right',
      prompt: '$ ',
      background: '#1e1e1e',
      color: '#f0f0f0',
    };
    case 'mermaid': return {
      source: 'flowchart LR\n  A[Start] --> B{Decide}\n  B -->|Yes| C[OK]\n  B -->|No| D[Stop]',
      background: '',
    };
    case 'qrcode': return {
      text: 'https://example.com',
      errorCorrection: 'M',
      background: '#ffffff',
      foreground: '#000000',
      margin: 1,
    };
    case 'container': return {
      children: [],
      clipOverflow: true,
    };
    case 'table': return makeTableContent(2, 2);
    case 'chart': return {
      type: 'bar',
      title: '',
      categories: ['Q1', 'Q2', 'Q3', 'Q4'],
      series: [
        { name: 'Revenue', values: [120, 150, 180, 210] },
      ],
      yAxis: { grid: true },
      legend: { show: false, position: 'bottom' },
    };
  }
  return {};
}

// makeTableContent builds a rows×cols table with placeholder text in each cell:
// the first row reads "Header N", body rows read "Cell N" (N = column). Used by
// defaultContent() and the toolbar's table size picker.
function makeTableContent(rows, cols) {
  return {
    rows: Array.from({ length: rows }, (_, r) => ({
      cells: Array.from({ length: cols }, (_, c) => ({
        markdown: r === 0 ? `Header ${c + 1}` : `Cell ${c + 1}`,
      })),
    })),
    columns: Array.from({ length: cols }, () => ({ width: null })),
    headerRow: true,
    cellPadding: 8,
    color: '#222',
    border: { color: '#cccccc', width: 0 },
  };
}

// ---------- Save / dirty ----------

// syncMoveStart pins every "move-start" action's destination to its target's
// start position (base position after init actions), so moving the element in
// the editor moves the destination with it. The server resolves it again at
// render time (model.ResolveMoveStart); this keeps previews, ghosts and the
// timeline honest in between.
function syncMoveStart(sl) {
  if (!sl || !Array.isArray(sl.actions)) return;
  let els = null;
  for (const a of sl.actions) {
    if (!a || a.type !== 'move-start') continue;
    els = els || targetableElements(sl);
    const el = els.find(e => e.id === a.target);
    if (!el) continue;
    const vp = visiblePos(el);
    a.to = a.to || {};
    if (!a.to.position || a.to.position.x !== vp.x || a.to.position.y !== vp.y) a.to.position = { x: vp.x, y: vp.y };
  }
}

function markDirty() {
  syncMoveStart(state.currentSlide);
  state.dirty = true;
  $('dirty').textContent = '● unsaved';
  $('dirty').classList.remove('clean');
  if (state.saveTimer) clearTimeout(state.saveTimer);
  state.saveTimer = setTimeout(saveNow, 1000);
  scheduleHistorySnapshot();
  if (window.Timeline) Timeline.scheduleRender();
}

let pasteAttempted = false;
let historyDebounce = null;
function scheduleHistorySnapshot() {
  if (historyDebounce) clearTimeout(historyDebounce);
  historyDebounce = setTimeout(() => {
    if (!state.currentSlide) return;
    const snap = JSON.stringify(state.currentSlide);
    const h = state.history;
    if (h.stack[h.cursor] === snap) return;
    h.stack = h.stack.slice(0, h.cursor + 1);
    h.stack.push(snap);
    if (h.stack.length > HISTORY_MAX) h.stack.shift();
    h.cursor = h.stack.length - 1;
    updateHistoryButtons();
  }, 400);
}

// A refused save must be visible: the label alone looked like a pending save.
async function saveNow() {
  try {
    await saveNowInner();
  } catch (e) {
    $('dirty').textContent = '! not saved: ' + (e && e.message || e);
    $('dirty').classList.remove('clean');
    throw e;
  }
}

async function saveNowInner() {
  if (state.saveTimer) { clearTimeout(state.saveTimer); state.saveTimer = null; }
  state.deck.title = $('deck-title').value;
  const editorOwned = {
    title: state.deck.title,
    author: state.deck.author || '',
    canvas: state.deck.canvas,
    theme: state.deck.theme || {},
    transition: state.deck.transition || null,
    showSlideNumbers: !!state.deck.showSlideNumbers,
    vars: state.deck.vars || {},
  };

  const staleConflicts = [];   // 409 with no merge possible
  const mergeConflicts = [];   // 200 with X-Slides-Conflicts header
  let slideGone = null;        // 410 — slide deleted concurrently

  const deckTask = (async () => {
    const fresh = await api.deck();
    const merged = { ...fresh, ...editorOwned };
    merged.slides = fresh.slides || [];
    // Server merges against fresh.version as the base; any slide-CRUD by
    // another tab between fresh-read and put is reconciled there.
    const res = await api.putDeck(merged, fresh.version || 0);
    if (res.status === 409) {
      staleConflicts.push({ kind: 'deck', current: res.body });
      return;
    }
    if (!res.ok) throw new Error('deck save failed: ' + res.status);
    state.deck = res.body;
    state.slideIDs = res.body.slides || [];
    if (res.conflicts) {
      mergeConflicts.push({ kind: 'deck', conflicts: res.conflicts });
    }
    if (res.body.slides && res.body.slides.length !== document.querySelectorAll('.thumb').length) {
      await refreshThumbs([]); // membership changed; only missing thumbs need a render
    }
  })();

  const tasks = [deckTask];
  if (state.currentSlide) {
    const id = state.currentSlide.id;
    const expected = state.currentSlideVersion || 0;
    const localCopy = state.currentSlide;
    tasks.push((async () => {
      const res = await api.putSlide(localCopy, expected);
      if (res.status === 410) {
        slideGone = id;
        return;
      }
      if (res.status === 409) {
        staleConflicts.push({ kind: 'slide', id, current: res.body, mine: localCopy });
        return;
      }
      if (!res.ok) throw new Error('slide save failed: ' + res.status);
      // Two cases for what the server wrote back:
      //   (1) clean save — version bumped by exactly +1. Our local model
      //       still matches what's on disk; just record the new version so
      //       the *next* save's If-Match is correct, and leave the undo
      //       stack alone.
      //   (2) merge happened — server reconciled our edits with concurrent
      //       changes from another editor. Local model is now diverged from
      //       disk; replace it with the merged result and reset history (we
      //       can't safely keep undo snapshots that don't reflect the
      //       merged state).
      if (state.currentSlide && state.currentSlide.id === id) {
        const cleanSave = !res.conflicts && (res.body.version || 0) === expected + 1;
        // Always advance the sync point — even on a merge, the server's
        // current version is what our next save's If-Match must reference.
        state.currentSlideVersion = res.body.version || 0;
        if (!cleanSave) {
          // Merge happened: server reconciled our edits with another
          // editor's. Replace local model and reset history (old undo
          // snapshots don't reflect the merged state).
          state.currentSlide = res.body;
          resetHistoryToCurrent();
          renderCanvas();
          renderInspector();
        }
      }
      if (res.conflicts) {
        mergeConflicts.push({ kind: 'slide', id, conflicts: res.conflicts });
      }
      state.thumbHTML[id] = stripAutoplay(await api.render(id));
      state.slideTitles[id] = res.body.title || '';
      renderRail();
    })());
  }
  await Promise.all(tasks);

  if (slideGone) {
    alert(`The slide "${slideGone}" was deleted by another editor while you were working. ` +
          `Your in-progress edits are still in your browser; switch slides to discard them, ` +
          `or duplicate the current state into a new slide to keep your work.`);
    // Don't clear dirty — the user still holds local edits to a now-gone slide.
    $('dirty').textContent = '⚠ slide deleted remotely';
    $('dirty').classList.remove('clean');
    return;
  }

  if (staleConflicts.length) {
    showSaveConflict(staleConflicts);
    return;
  }

  state.dirty = false;
  $('dirty').textContent = '✓ saved';
  $('dirty').classList.add('clean');
  // A save just produced a new attributed version; refresh the log if it's open.
  if (historyPanelOpen()) renderHistoryPanel();

  if (mergeConflicts.length) {
    showMergeOverrideToast(mergeConflicts);
  }
}

// showMergeOverrideToast tells the user that some of their edits were
// overridden by another editor's concurrent change. Non-blocking — the save
// already succeeded and their unconflicted edits are saved.
function showMergeOverrideToast(items) {
  const lines = [];
  for (const it of items) {
    const c = it.conflicts;
    if (it.kind === 'slide') {
      const counts = [];
      if (c.el.length) counts.push(`${c.el.length} element${c.el.length === 1 ? '' : 's'}`);
      if (c.fields.length) counts.push(c.fields.join('/'));
      lines.push(`Slide: ${counts.join(', ')} overridden by another editor`);
    } else if (it.kind === 'deck') {
      const counts = [];
      if (c.deckFields.length) counts.push(c.deckFields.join('/'));
      if (c.slides.length) counts.push(`${c.slides.length} slide${c.slides.length === 1 ? '' : 's'}`);
      lines.push(`Deck: ${counts.join(', ')} overridden by another editor`);
    }
  }
  // Cheap, visible, dismissable — alert is acceptable for v1; a proper toast
  // component can replace this in Phase 4 polish.
  console.warn('merge override:', items);
  const banner = $('dirty');
  banner.textContent = '⚠ merged · ' + lines[0];
  banner.classList.remove('clean');
  banner.title = lines.join('\n');
  // Clear after the user makes their next edit; markDirty resets the text.
}

// Surface a save conflict. For each conflicted entity (deck or slide) the
// user can either "Keep mine" (force-save with the server's new version as
// If-Match — overwriting whatever the other tab wrote) or "Take theirs"
// (discard local changes, snapshot to undo first so it's recoverable).
function showSaveConflict(conflicts) {
  const banner = $('dirty');
  banner.textContent = '⚠ conflict — click to resolve';
  banner.classList.remove('clean');
  banner.onclick = async () => {
    banner.onclick = null;
    for (const c of conflicts) {
      const choice = await promptConflictChoice(c);
      if (choice === 'mine') {
        if (c.kind === 'slide') {
          state.currentSlideVersion = c.current ? c.current.version || 0 : 0;
        } else if (c.kind === 'deck') {
          state.deck.version = c.current ? c.current.version : 0;
        }
      } else if (choice === 'theirs') {
        if (c.kind === 'slide') {
          // Snapshot to undo first so the user can recover their edits.
          scheduleHistorySnapshot();
          state.currentSlide = c.current;
          state.currentSlideVersion = c.current.version || 0;
          resetHistoryToCurrent();
          renderCanvas();
          renderInspector();
        } else if (c.kind === 'deck') {
          state.deck = c.current;
          state.slideIDs = c.current.slides || [];
          await refreshThumbs();
        }
      }
    }
    // Retry the save with whatever the user decided to keep.
    saveNow();
  };
}

// Minimal blocking prompt — `confirm()` is enough for v1 of the conflict UI.
// Returns 'mine' | 'theirs' | 'cancel'.
function promptConflictChoice(c) {
  const label = c.kind === 'slide' ? `slide "${c.current?.title || c.id}"` : 'deck';
  const ok = confirm(
    `Conflict on ${label}: another editor saved while you were working.\n\n` +
    `OK = keep your changes (overwrite theirs)\n` +
    `Cancel = take their changes (discard yours; can be undone)`
  );
  return Promise.resolve(ok ? 'mine' : 'theirs');
}

// ---------- Slide CRUD ----------

function defaultSlideBody() {
  return {
    background: { color: '#ffffff' },
    elements: [{
      id: 'e1',
      type: 'text',
      position: { x: 200, y: 460 },
      size: { w: 1520, h: 160 },
      transform: { scale: { x: 1, y: 1 }, rotate: 0, skew: { x: 0, y: 0 } },
      align: { h: 'center', v: 'middle' },
      z: 1,
      content: { markdown: 'New slide', fontSize: '96px', color: '#222' },
    }],
  };
}

// slideTemplateList returns the slides marked "template for new", in deck order,
// as {id, title} — the choices offered (besides "empty") by the add picker.
function slideTemplateList() {
  return state.slideIDs
    .filter(id => state.slideTemplates && state.slideTemplates[id])
    .map(id => ({ id, title: (state.slideTitles && state.slideTitles[id]) || 'Untitled' }));
}

// addSlideAfter is the single entry point for both the top "+ Slide" button and
// the per-thumbnail "+". With no templates defined it adds an empty slide
// immediately; otherwise it opens a picker (Empty vs. a copy of each template)
// anchored at the clicked button. The new slide is inserted after `afterId`
// (the currently selected slide for the top button, that thumb for the rail).
function addSlideAfter(afterId, anchorEl) {
  const tpls = slideTemplateList();
  if (!tpls.length) { createEmptySlideAfter(afterId); return; }
  openSlideAddMenu(anchorEl, afterId, tpls);
}

async function afterSlideCreate(created) {
  state.deck = await api.deck();
  state.slideIDs = state.deck.slides;
  await refreshThumbs([created.id]);
  await selectSlide(created.id);
}

async function createEmptySlideAfter(afterId) {
  const created = await api.newSlide(defaultSlideBody(), afterId);
  await afterSlideCreate(created);
}

async function createFromTemplateAfter(tplId, afterId) {
  const tpl = await api.slide(tplId);
  // The new slide is a fresh copy, not itself a template, and gets its own id.
  delete tpl.id;
  tpl.version = 0;
  tpl.template = false;
  const created = await api.newSlide(tpl, afterId);
  await afterSlideCreate(created);
}

let slideAddMenuOutside = null;
function closeSlideAddMenu() {
  const m = $('slide-add-menu');
  if (m) m.remove();
  if (slideAddMenuOutside) { document.removeEventListener('mousedown', slideAddMenuOutside); slideAddMenuOutside = null; }
}

function openSlideAddMenu(anchor, afterId, tpls) {
  closeSlideAddMenu();
  const menu = document.createElement('div');
  menu.id = 'slide-add-menu';
  menu.className = 'slide-add-menu';
  // Each choice is a card: a live thumbnail preview + a name. "Empty slide" gets
  // a blank frame so it reads the same as the templates.
  const card = (kind, id, label) =>
    `<button class="slide-add-card" data-kind="${kind}"${id ? ` data-id="${escAttr(id)}"` : ''} title="${escAttr(label)}">
       <span class="thumb-frame slide-add-thumb"${kind === 'empty' ? ' data-empty="1"' : ''}></span>
       <span class="slide-add-name">${escHTML(label)}</span>
     </button>`;
  menu.innerHTML =
    card('empty', '', 'Empty slide') +
    `<div class="slide-add-menu-sep"></div>` +
    tpls.map(t => card('tpl', t.id, t.title)).join('');
  document.body.appendChild(menu);

  // Paint the preview thumbnails now that the frames are laid out (clientWidth
  // is needed for fitThumb's scale). The empty card stays a blank canvas-colour box.
  menu.querySelectorAll('.slide-add-thumb').forEach(frame => {
    if (frame.dataset.empty) return;
    const btn = frame.closest('[data-id]');
    if (btn) paintThumbFrame(frame, btn.dataset.id);
  });

  // Anchor below the button, clamped into the viewport.
  const r = anchor ? anchor.getBoundingClientRect() : { left: 20, bottom: 60 };
  const mw = menu.offsetWidth, mh = menu.offsetHeight;
  let left = r.left, top = r.bottom + 4;
  if (left + mw > window.innerWidth - 8) left = Math.max(8, window.innerWidth - mw - 8);
  if (top + mh > window.innerHeight - 8) top = Math.max(8, r.top - mh - 4);
  menu.style.left = left + 'px';
  menu.style.top = top + 'px';
  menu.querySelectorAll('button').forEach(b => b.onclick = () => {
    const kind = b.dataset.kind;
    closeSlideAddMenu();
    if (kind === 'empty') createEmptySlideAfter(afterId);
    else createFromTemplateAfter(b.dataset.id, afterId);
  });
  // Defer so the click that opened the menu doesn't immediately close it.
  slideAddMenuOutside = e => { if (!(e.target instanceof Element) || !e.target.closest('#slide-add-menu')) closeSlideAddMenu(); };
  setTimeout(() => document.addEventListener('mousedown', slideAddMenuOutside), 0);
}

// duplicateSelection clones the selected elements in place (offset 32px) and
// selects the clones. Shared by the Cmd/Ctrl-D shortcut and the context menu.
function duplicateSelection() {
  const sl = state.currentSlide;
  if (!sl || !state.selectedIDs.size) return;
  pushHistory();
  const group = sl.elements.filter(x => state.selectedIDs.has(x.id));
  const newIDs = new Set();
  let primaryNewID = null;
  for (const sel of group) {
    const copy = JSON.parse(JSON.stringify(sel));
    copy.id = 'e' + Math.random().toString(36).slice(2, 8);
    copy.position.x += 32;
    copy.position.y += 32;
    sl.elements.push(copy);
    newIDs.add(copy.id);
    if (sel.id === state.selectedElID) primaryNewID = copy.id;
  }
  state.selectedIDs = newIDs;
  state.selectedElID = primaryNewID || (newIDs.size ? [...newIDs][0] : null);
  commitDirty(); renderCanvas(); renderInspector();
}

// selectAllElements selects every top-level element on the current slide.
function selectAllElements() {
  const sl = state.currentSlide;
  if (!sl || !sl.elements.length) return;
  state.selectedIDs = new Set(sl.elements.map(e => e.id));
  state.selectedElID = sl.elements[sl.elements.length - 1].id;
  renderCanvas(); renderInspector(); markPresenceDirty();
}

// ─── Generic right-click context menu ────────────────────────────────────
//
// showContextMenu(x, y, items) renders a floating menu at viewport (x,y),
// clamped on-screen. Each item is { label, action } (a normal row), { sep:true }
// (a divider), { label, submenu:[...] } (a nested fly-out, hovered to open), or
// carries disabled:true / danger:true. Closes on selection, outside click,
// Escape, scroll, or another menu opening.

let ctxMenuOutside = null;
let ctxMenuKey = null;
let ctxMenuEls = []; // every open menu element (root + open submenus), by depth

function closeContextMenu() {
  for (const m of ctxMenuEls) m.remove();
  ctxMenuEls = [];
  if (ctxMenuOutside) { document.removeEventListener('mousedown', ctxMenuOutside, true); ctxMenuOutside = null; }
  if (ctxMenuKey) { document.removeEventListener('keydown', ctxMenuKey, true); ctxMenuKey = null; }
}

// Remove any open submenus deeper than `depth` (used when the pointer moves to a
// sibling row, so a stale fly-out from another row doesn't linger).
function closeMenusDeeperThan(depth) {
  ctxMenuEls = ctxMenuEls.filter(m => {
    if (Number(m.dataset.depth) > depth) { m.remove(); return false; }
    return true;
  });
}

function buildMenuEl(items, depth) {
  const menu = document.createElement('div');
  menu.className = 'context-menu';
  menu.dataset.depth = depth;
  for (const it of items) {
    if (it.sep) {
      const d = document.createElement('div');
      d.className = 'context-menu-sep';
      menu.appendChild(d);
      continue;
    }
    const b = document.createElement('button');
    b.type = 'button';
    if (it.danger) b.classList.add('danger');
    if (it.submenu) {
      b.classList.add('has-submenu');
      const lab = document.createElement('span'); lab.textContent = it.label;
      const arr = document.createElement('span'); arr.className = 'submenu-arrow'; arr.textContent = '▸';
      b.append(lab, arr);
      if (it.disabled) {
        b.disabled = true;
      } else {
        b.addEventListener('mouseenter', () => {
          if (b.classList.contains('submenu-open')) return;
          menu.querySelectorAll('button.submenu-open').forEach(x => x.classList.remove('submenu-open'));
          closeMenusDeeperThan(depth);
          b.classList.add('submenu-open');
          const child = buildMenuEl(it.submenu, depth + 1);
          ctxMenuEls.push(child);
          document.body.appendChild(child);
          positionSubmenu(child, b.getBoundingClientRect());
        });
      }
    } else {
      b.textContent = it.label;
      if (it.disabled) {
        b.disabled = true;
      } else {
        b.onclick = () => { closeContextMenu(); it.action(); };
      }
      // Hovering a plain row closes any fly-out a sibling opened.
      b.addEventListener('mouseenter', () => {
        menu.querySelectorAll('button.submenu-open').forEach(x => x.classList.remove('submenu-open'));
        closeMenusDeeperThan(depth);
      });
    }
    menu.appendChild(b);
  }
  return menu;
}

// Position a fly-out to the right of its anchor row, flipping left and/or
// nudging up when it would overflow the viewport.
function positionSubmenu(menu, anchor) {
  const mw = menu.offsetWidth, mh = menu.offsetHeight;
  let left = anchor.right - 2;
  if (left + mw > window.innerWidth - 8) left = Math.max(8, anchor.left - mw + 2);
  let top = anchor.top - 4;
  if (top + mh > window.innerHeight - 8) top = Math.max(8, window.innerHeight - mh - 8);
  menu.style.left = left + 'px';
  menu.style.top = top + 'px';
}

function showContextMenu(x, y, items) {
  closeContextMenu();
  closeSlideAddMenu();
  const menu = buildMenuEl(items, 0);
  menu.id = 'editor-context-menu';
  ctxMenuEls.push(menu);
  document.body.appendChild(menu);
  // Clamp into the viewport (open up/left if it would overflow).
  const mw = menu.offsetWidth, mh = menu.offsetHeight;
  let left = x, top = y;
  if (left + mw > window.innerWidth - 8) left = Math.max(8, x - mw);
  if (top + mh > window.innerHeight - 8) top = Math.max(8, window.innerHeight - mh - 8);
  menu.style.left = left + 'px';
  menu.style.top = top + 'px';
  // Defer outside-close so the opening event doesn't immediately dismiss it.
  // A click inside any menu (root or fly-out) counts as inside.
  ctxMenuOutside = e => { if (!(e.target instanceof Element) || !e.target.closest('.context-menu')) closeContextMenu(); };
  ctxMenuKey = e => { if (e.key === 'Escape') { e.preventDefault(); closeContextMenu(); } };
  setTimeout(() => {
    document.addEventListener('mousedown', ctxMenuOutside, true);
    document.addEventListener('keydown', ctxMenuKey, true);
  }, 0);
}

// Build the menu items for a right-clicked element (or multi-selection).
function elementContextItems() {
  const multi = state.selectedIDs.size > 1;
  const r = findElementAndOwner(state.selectedElID);
  const el = r ? r.el : null;
  const items = [
    { label: 'Cut', action: cutSelection },
    { label: 'Copy', action: copySelection },
    { label: 'Duplicate', action: duplicateSelection },
    { label: multi ? 'Delete elements' : 'Delete', danger: true, action: () => { removeElementsByID(new Set(state.selectedIDs)); selectOnly(null); commitDirty(); renderCanvas(); renderInspector(); } },
    { sep: true },
    { label: 'Bring to front', action: () => changeOrder('front') },
    { label: 'Bring forward', action: () => changeOrder('fwd') },
    { label: 'Send backward', action: () => changeOrder('backwd') },
    { label: 'Send to back', action: () => changeOrder('bottom') },
    { sep: true },
    { label: 'Group', disabled: !multi, action: groupSelection },
    { label: 'Ungroup', disabled: !(el && el.groupId), action: ungroupSelection },
  ];
  if (el) {
    items.push({ sep: true });
    items.push({ label: el.lockPosition ? 'Unlock position' : 'Lock position', action: () => { el.lockPosition = !el.lockPosition; commitDirty(); renderCanvas(); renderInspector(); } });
    items.push({ label: 'Animate…', action: () => { selectOnly(el.id); renderCanvas(); renderInspector(); openTimeline(); } });
    items.push({ label: 'Rename…', action: () => { selectOnly(el.id); renderInspector(); const n = $('i-el-name'); if (n) { n.focus(); n.select(); } } });
  }
  return items;
}

function emptyCanvasContextItems() {
  return [
    { label: 'Paste', action: () => pasteFromClipboard() },
    { label: 'Select all', disabled: !(state.currentSlide && state.currentSlide.elements.length), action: selectAllElements },
    { sep: true },
    { label: 'Add text', action: () => addElement('text') },
    { label: 'Add shape', action: () => addElement('shape', { shape: 'rect' }) },
    { label: 'Add image…', action: () => addElement('image') },
  ];
}

function slideThumbContextItems(id) {
  const isTpl = !!(state.slideTemplates && state.slideTemplates[id]);
  const vis = state.slideVis[id] || '';
  const visItem = (mode, label) => ({ label: (vis === mode ? '✓ ' : '\u2003') + label, action: () => setSlideVisibility(id, mode) });
  return [
    { label: 'Add slide after', action: () => addSlideAfter(id, null) },
    { label: 'Duplicate slide', action: () => duplicate(id) },
    { label: 'Show only when…', action: () => setSlideOnlyIf(id) },
    { sep: true },
    { label: 'Export', submenu: [
      { label: 'PDF', action: () => exportSlidePDFById(id) },
      { label: 'PNG', action: () => exportSlidePNGById(id) },
      { label: 'JSON', submenu: [
        { label: 'Copy to clipboard', action: () => exportSlideJSONClipboard(id) },
        { label: 'Download .json file', action: () => exportSlideJSONById(id) },
      ] },
    ] },
    { label: 'Import slide after', submenu: [
      { label: 'From clipboard (JSON)', action: () => importSlideJSONClipboard(id) },
      { label: 'From .json file', action: () => importSlideJSONFile(id) },
    ] },
    { sep: true },
    { label: isTpl ? 'Unmark template' : 'Mark as template', action: () => toggleSlideTemplate(id) },
    { label: 'Visibility', submenu: [
      visItem('', 'Viewer and print'),
      visItem('viewOnly', 'Viewer only (not printed)'),
      visItem('printOnly', 'Print only (not in viewer)'),
      visItem('hidden', 'Hidden (editor only)'),
    ] },
    { sep: true },
    { label: 'Delete slide', danger: true, action: () => deleteSlide(id) },
  ];
}

// toggleSlideTemplate flips the "template for new" flag for a slide. For the
// current slide it edits the live model (saved via autosave); for any other it
// reads, flips, and writes immediately. Keeps state.slideTemplates + rail in sync.
async function toggleSlideTemplate(id) {
  const next = !(state.slideTemplates && state.slideTemplates[id]);
  if (state.currentSlide && state.currentSlide.id === id) {
    state.currentSlide.template = next;
    markDirty();
    renderInspector();
  } else {
    let sl;
    try { sl = await api.slide(id); } catch (e) { console.warn('toggleSlideTemplate read', id, e); return; }
    sl.template = next;
    try { await api.putSlide(sl, sl.version || 0); } catch (e) { console.warn('toggleSlideTemplate write', id, e); return; }
  }
  if (next) state.slideTemplates[id] = true; else delete state.slideTemplates[id];
  renderRail();
}

// wireContextMenus attaches the right-click handlers. Canvas distinguishes
// element vs empty area; the rail uses event delegation so it survives rebuilds.
function wireContextMenus() {
  const scaler = $('canvas-scaler');
  if (scaler) scaler.addEventListener('contextmenu', e => {
    // Let text being edited keep the native menu (spellcheck/clipboard).
    if (e.target.closest('.editing-text, [contenteditable="true"]')) return;
    const node = e.target.closest('.el[data-id]');
    e.preventDefault();
    if (node) {
      // Right-click selects the element unless it's already part of the selection.
      const id = node.dataset.id;
      if (!state.selectedIDs.has(id)) { selectOnly(id); renderCanvas(); renderInspector(); }
      showContextMenu(e.clientX, e.clientY, elementContextItems());
    } else {
      showContextMenu(e.clientX, e.clientY, emptyCanvasContextItems());
    }
  });

  const rail = $('rail-list');
  if (rail) rail.addEventListener('contextmenu', e => {
    const thumb = e.target.closest('.thumb[data-id]');
    if (!thumb) return;
    e.preventDefault();
    showContextMenu(e.clientX, e.clientY, slideThumbContextItems(thumb.dataset.id));
  });
}

async function duplicate(id) {
  const created = await api.duplicate(id);
  state.deck = await api.deck();
  state.slideIDs = state.deck.slides;
  await refreshThumbs([created.id]);
  await selectSlide(created.id);
}

function changeOrder(dir) {
  const sl = state.currentSlide;
  if (!sl) return;
  pushHistory();

  if (dir === 'front') {
    let maxZ = sl.elements.reduce((m, e) => Math.max(m, e.z || 0), 0);
    const selected = sl.elements.filter(e => state.selectedIDs.has(e.id)).sort((a, b) => (a.z || 0) - (b.z || 0));
    for (const el of selected) {
      if ((el.z || 0) === maxZ && selected.length === 1) continue;
      maxZ++;
      el.z = maxZ;
    }
  } else if (dir === 'bottom') {
    let minZ = sl.elements.reduce((m, e) => Math.min(m, e.z || 0), 0);
    const selected = sl.elements.filter(e => state.selectedIDs.has(e.id)).sort((a, b) => (b.z || 0) - (a.z || 0));
    for (const el of selected) {
      if ((el.z || 0) === minZ && selected.length === 1) continue;
      minZ--;
      el.z = minZ;
    }
  } else if (dir === 'fwd') {
    const sorted = [...sl.elements].sort((a, b) => {
      const diff = (a.z || 0) - (b.z || 0);
      if (diff !== 0) return diff;
      return a.id.localeCompare(b.id);
    });
    for (let i = sorted.length - 2; i >= 0; i--) {
      const el = sorted[i];
      if (!state.selectedIDs.has(el.id)) continue;

      const nextEl = sorted[i+1];
      if (state.selectedIDs.has(nextEl.id)) continue;

      const tmpZ = el.z || 0;
      el.z = nextEl.z || 0;
      nextEl.z = tmpZ;

      sorted[i] = nextEl;
      sorted[i+1] = el;

      if (el.z === nextEl.z) {
        el.z = (nextEl.z || 0) + 1;
      }
    }
  } else if (dir === 'backwd') {
    const sorted = [...sl.elements].sort((a, b) => {
      const diff = (a.z || 0) - (b.z || 0);
      if (diff !== 0) return diff;
      return a.id.localeCompare(b.id);
    });
    for (let i = 1; i < sorted.length; i++) {
      const el = sorted[i];
      if (!state.selectedIDs.has(el.id)) continue;

      const prevEl = sorted[i-1];
      if (state.selectedIDs.has(prevEl.id)) continue;

      const tmpZ = el.z || 0;
      el.z = prevEl.z || 0;
      prevEl.z = tmpZ;

      sorted[i] = prevEl;
      sorted[i-1] = el;

      if (el.z === prevEl.z) {
        el.z = (prevEl.z || 0) - 1;
      }
    }
  }

  commitDirty();
  renderCanvas();
  renderInspector();
}

function alignSelection(kind) {
  const sl = state.currentSlide;
  if (!sl) return;
  let group = sl.elements.filter(e => state.selectedIDs.has(e.id));
  if (group.length < 2 && (kind === 'dist-h' || kind === 'dist-v')) return;
  if (group.length === 0) return;
  pushHistory();

  // Use canvas as the alignment frame when only 1 element is selected.
  if (group.length === 1) {
    const el = group[0];
    const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
    switch (kind) {
      case 'left':   el.position.x = 0; break;
      case 'right':  el.position.x = cw - el.size.w; break;
      case 'center': el.position.x = Math.round((cw - el.size.w) / 2); break;
      case 'top':    el.position.y = 0; break;
      case 'bottom': el.position.y = ch - el.size.h; break;
      case 'middle': el.position.y = Math.round((ch - el.size.h) / 2); break;
    }
    commitDirty(); renderCanvas(); renderInspector();
    return;
  }

  // Multi-select: align relative to the group's bounding box.
  const minX = Math.min(...group.map(e => e.position.x));
  const minY = Math.min(...group.map(e => e.position.y));
  const maxX = Math.max(...group.map(e => e.position.x + e.size.w));
  const maxY = Math.max(...group.map(e => e.position.y + e.size.h));
  const midX = (minX + maxX) / 2;
  const midY = (minY + maxY) / 2;

  switch (kind) {
    case 'left':   group.forEach(e => e.position.x = minX); break;
    case 'right':  group.forEach(e => e.position.x = maxX - e.size.w); break;
    case 'center': group.forEach(e => e.position.x = Math.round(midX - e.size.w / 2)); break;
    case 'top':    group.forEach(e => e.position.y = minY); break;
    case 'bottom': group.forEach(e => e.position.y = maxY - e.size.h); break;
    case 'middle': group.forEach(e => e.position.y = Math.round(midY - e.size.h / 2)); break;
    case 'dist-h': {
      const sorted = [...group].sort((a, b) => a.position.x - b.position.x);
      const totalW = sorted.reduce((s, e) => s + e.size.w, 0);
      const span = (maxX - minX) - totalW;
      const gap = sorted.length > 1 ? span / (sorted.length - 1) : 0;
      let x = minX;
      sorted.forEach(e => { e.position.x = Math.round(x); x += e.size.w + gap; });
      break;
    }
    case 'dist-v': {
      const sorted = [...group].sort((a, b) => a.position.y - b.position.y);
      const totalH = sorted.reduce((s, e) => s + e.size.h, 0);
      const span = (maxY - minY) - totalH;
      const gap = sorted.length > 1 ? span / (sorted.length - 1) : 0;
      let y = minY;
      sorted.forEach(e => { e.position.y = Math.round(y); y += e.size.h + gap; });
      break;
    }
  }
  commitDirty(); renderCanvas(); renderInspector();
}

async function onPaste(e) {
  // Suppress the keydown-based fallback since the real event fired.
  pasteAttempted = false;
  // Don't hijack paste in inputs/textareas/contenteditable text edits.
  const t = e.target;
  if (t && t.matches && t.matches('input, textarea, [contenteditable=true]')) return;
  if (assetPicker.open) return; // let the modal handle its own pastes if any
  if (!state.currentSlide) return;
  const cd = e.clipboardData;
  if (!cd) return;

  // 1. Pasted image data (a screenshot, a Slack image, an OS clipboard image, ...)
  for (const item of cd.items) {
    if (item.kind === 'file' && item.type.startsWith('image/')) {
      const file = item.getAsFile();
      if (!file) continue;
      e.preventDefault();
      pushHistory();
      const path = await uploadFile(file);
      if (!path) return;
      const bare = stripAssetPrefix(path);
      // Try to use the image's natural size, capped by canvas.
      let w = 800, h = 600;
      try {
        const dims = await imageDimensions(assetDisplayURL(bare));
        if (dims) {
          const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
          const maxW = cw * 0.8, maxH = ch * 0.8;
          const r = Math.min(maxW / dims.w, maxH / dims.h, 1);
          w = Math.round(dims.w * r);
          h = Math.round(dims.h * r);
        }
      } catch (_) {}
      const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
      const maxZ = state.currentSlide.elements.reduce((m, x) => Math.max(m, x.z || 0), 0);
      const newEl = {
        id: 'e' + Math.random().toString(36).slice(2, 8),
        type: 'image',
        position: { x: Math.round((cw - w) / 2), y: Math.round((ch - h) / 2) },
        size: { w, h },
        transform: { scale: { x: 1, y: 1 }, rotate: 0, skew: { x: 0, y: 0 } },
        align: { h: 'center', v: 'middle' },
        z: maxZ + 1,
        content: { src: bare, fit: 'contain', fitSrc: bare },
      };
      state.currentSlide.elements.push(newEl);
      selectOnly(newEl.id);
      commitDirty(); renderCanvas(); renderInspector();
      return;
    }
  }

  // 2. slides:el: payload (cross-tab element copy/paste).
  const text = cd.getData('text/plain');
  if (text && text.startsWith('slides:el:')) {
    e.preventDefault();
    try {
      const payload = JSON.parse(text.slice('slides:el:'.length));
      pasteElementPayload(payload);
    } catch (err) { console.warn('paste payload parse', err); }
    return;
  }
  // Otherwise let the browser handle (e.g. paste plain text into a focused
  // contenteditable, which we already skipped above).
}

function imageDimensions(src) {
  return new Promise(resolve => {
    const img = new Image();
    img.onload = () => resolve({ w: img.naturalWidth, h: img.naturalHeight });
    img.onerror = () => resolve(null);
    img.src = src;
  });
}

function copySelection() {
  const sl = state.currentSlide;
  if (!sl || !state.selectedIDs.size) return;
  // Selection already includes whole groups (selectOnly/selectToggle expand
  // by group), so this naturally covers "copy a group". Slide-source order
  // is preserved.
  const elements = sl.elements
    .filter(x => state.selectedIDs.has(x.id))
    .map(x => JSON.parse(JSON.stringify(x)));
  const payload = { __srcSlide: state.currentID, elements };
  state.clipboard = payload;
  if (navigator.clipboard?.writeText) {
    navigator.clipboard.writeText('slides:el:' + JSON.stringify(payload)).catch(() => {});
  }
}

function cutSelection() {
  const sl = state.currentSlide;
  if (!sl || !state.selectedIDs.size) return;
  copySelection();
  pushHistory();
  removeElementsByID(state.selectedIDs);
  state.selectedIDs = new Set();
  state.selectedElID = null;
  commitDirty(); renderCanvas(); renderInspector();
}

function groupSelection() {
  const sl = state.currentSlide;
  if (!sl || state.selectedIDs.size < 2) return;
  pushHistory();
  // If any selected element already belongs to a group, pull all peers of those
  // groups into the new group too — re-grouping a partial group would split it.
  const expanded = expandGroups(state.selectedIDs);
  const gid = 'g' + Math.random().toString(36).slice(2, 10);
  for (const el of sl.elements) {
    if (expanded.has(el.id)) el.groupId = gid;
  }
  state.selectedIDs = new Set(expanded);
  commitDirty(); renderCanvas(); renderInspector();
}

function ungroupSelection() {
  const sl = state.currentSlide;
  if (!sl || !state.selectedIDs.size) return;
  // Drop groupId from every selected element AND every peer in their groups,
  // so "ungroup" removes the whole group even when only one member is selected.
  const expanded = expandGroups(state.selectedIDs);
  let touched = false;
  for (const el of sl.elements) {
    if (expanded.has(el.id) && el.groupId) {
      delete el.groupId;
      touched = true;
    }
  }
  if (!touched) return;
  pushHistory();
  commitDirty(); renderCanvas(); renderInspector();
}

function pasteElementPayload(payload) {
  if (!payload || !state.currentSlide) return;
  pushHistory();
  const data = JSON.parse(JSON.stringify(payload));
  // Normalize: legacy single-element clipboard or the new {elements:[...]} shape.
  const elements = Array.isArray(data.elements) ? data.elements : [data];
  if (!elements.length) return;
  const sameSlide = data.__srcSlide && data.__srcSlide === state.currentID;
  // Re-key group ids: every distinct old groupId in the payload maps to a fresh
  // groupId so the pasted copy is its own group, not merged with any existing
  // group on the target slide.
  const groupRemap = {};
  const newGroupID = () => 'g' + Math.random().toString(36).slice(2, 10);
  const newIDs = [];
  for (const src of elements) {
    delete src.__srcSlide;
    src.id = 'e' + Math.random().toString(36).slice(2, 8);
    if (src.groupId) {
      if (!groupRemap[src.groupId]) groupRemap[src.groupId] = newGroupID();
      src.groupId = groupRemap[src.groupId];
    }
    if (sameSlide) {
      src.position.x = (src.position.x || 0) + 32;
      src.position.y = (src.position.y || 0) + 32;
    }
    state.currentSlide.elements.push(src);
    newIDs.push(src.id);
  }
  // Select all pasted elements; primary = first.
  state.selectedIDs = new Set(newIDs);
  state.selectedElID = newIDs[0];
  commitDirty(); renderCanvas(); renderInspector();
}

async function pasteFromClipboard() {
  let payload = state.clipboard;
  if (!payload && navigator.clipboard?.readText) {
    try {
      const text = await navigator.clipboard.readText();
      if (text.startsWith('slides:el:')) {
        payload = JSON.parse(text.slice('slides:el:'.length));
      }
    } catch (_) {}
  }
  if (payload) pasteElementPayload(payload);
}

async function deleteSlide(id) {
  if (!(await uiConfirm('Delete Slide', 'Are you sure you want to delete this slide?', 'Delete'))) return;
  // Remember where the slide sat so we can fall back to its neighbour
  // (the previous slide, or the new first if it was at the top).
  const prevIdx = state.slideIDs.indexOf(id);
  await api.delSlide(id);
  state.deck = await api.deck();
  state.slideIDs = state.deck.slides;
  delete state.thumbHTML[id];
  if (state.currentID === id) {
    state.currentID = null;
    state.currentSlide = null;
    selectOnly(null);
  }
  renderRail();
  if (state.slideIDs.length && !state.currentID) {
    const nextIdx = Math.min(Math.max(prevIdx - 1, 0), state.slideIDs.length - 1);
    await selectSlide(state.slideIDs[nextIdx]);
  } else {
    renderCanvas();
    renderInspector();
  }
}

// ---------- Layout ----------

// renderNotesPane mirrors the current slide's `notes` into the bottom pane's
// textarea. Cheap; called from renderCanvas on every slide/selection change.
// Never clobbers the caret while the author is typing in the pane itself.
function renderNotesPane() {
  const ta = $('notes-pane-text');
  if (!ta) return;
  const sl = state.currentSlide;
  if (!sl) {
    ta.disabled = true;
    if (document.activeElement !== ta) ta.value = '';
    return;
  }
  ta.disabled = false;
  const v = sl.notes || '';
  if (document.activeElement !== ta && ta.value !== v) ta.value = v;
}

// initNotesPane wires the bottom speaker-notes pane: editing (synced with the
// inspector's Notes field), the collapse toggle, the drag-to-resize grip, and
// the A−/A+ font-size buttons. Collapse state, expanded height, and font size
// each persist to localStorage. The first two feed --notes-h on .canvas-area,
// which the stage subtracts so the slide rescales into the space that's left.
// Font size is editor-only (the textarea's display), not slide content.
function initNotesPane() {
  const pane = $('notes-pane');
  const ta = $('notes-pane-text');
  const toggle = $('notes-pane-toggle');
  const grip = $('notes-resize');
  const area = $('canvas-area');
  if (!pane || !ta || !area) return;

  const COLLAPSE_KEY = 'slides:editor:notesCollapsed';
  const HEIGHT_KEY = 'slides:editor:notesH';
  const FONT_KEY = 'slides:editor:notesFont';
  const COLLAPSED_H = 30; // matches .notes-pane-head height
  const MIN_H = 80, MAX_H = 480;
  const MIN_FONT = 10, MAX_FONT = 32, DEFAULT_FONT = 13;

  let collapsed = localStorage.getItem(COLLAPSE_KEY) === '1';
  let height = parseInt(localStorage.getItem(HEIGHT_KEY) || '', 10);
  if (!Number.isFinite(height)) height = 170;
  height = Math.max(MIN_H, Math.min(MAX_H, height));

  let fontSize = parseInt(localStorage.getItem(FONT_KEY) || '', 10);
  if (!Number.isFinite(fontSize)) fontSize = DEFAULT_FONT;
  fontSize = Math.max(MIN_FONT, Math.min(MAX_FONT, fontSize));
  function applyFont() {
    ta.style.fontSize = fontSize + 'px';
    const dec = $('notes-font-dec'), inc = $('notes-font-inc');
    if (dec) dec.disabled = fontSize <= MIN_FONT;
    if (inc) inc.disabled = fontSize >= MAX_FONT;
  }
  function bumpFont(delta) {
    fontSize = Math.max(MIN_FONT, Math.min(MAX_FONT, fontSize + delta));
    try { localStorage.setItem(FONT_KEY, String(fontSize)); } catch {}
    applyFont();
  }
  if ($('notes-font-dec')) $('notes-font-dec').onclick = () => bumpFont(-1);
  if ($('notes-font-inc')) $('notes-font-inc').onclick = () => bumpFont(+1);

  function apply() {
    area.style.setProperty('--notes-h', (collapsed ? COLLAPSED_H : height) + 'px');
    pane.classList.toggle('collapsed', collapsed);
    toggle.textContent = collapsed ? '▴' : '▾';
    toggle.title = collapsed ? 'Show pane' : 'Hide pane';
    if (typeof fitCanvas === 'function') fitCanvas();
    if (!collapsed && tab === 'timeline' && window.Timeline) Timeline.render();
  }

  // Tabs: speaker notes | action timeline. The choice persists.
  const TAB_KEY = 'slides:editor:paneTab';
  let tab = localStorage.getItem(TAB_KEY) === 'timeline' ? 'timeline' : 'notes';
  function applyTab() {
    pane.dataset.tab = tab;
    pane.querySelectorAll('[data-pane-tab]').forEach(b => {
      const on = b.dataset.paneTab === tab;
      b.classList.toggle('active', on);
      b.setAttribute('aria-selected', on ? 'true' : 'false');
    });
  }
  pane.querySelectorAll('[data-pane-tab]').forEach(b => {
    b.onclick = () => {
      tab = b.dataset.paneTab;
      try { localStorage.setItem(TAB_KEY, tab); } catch {}
      applyTab();
      if (collapsed) {
        collapsed = false;
        try { localStorage.setItem(COLLAPSE_KEY, '0'); } catch {}
      }
      apply();
    };
  });
  applyTab();
  if (window.Timeline) Timeline.init();

  toggle.onclick = () => {
    collapsed = !collapsed;
    try { localStorage.setItem(COLLAPSE_KEY, collapsed ? '1' : '0'); } catch {}
    apply();
  };

  ta.oninput = () => {
    const sl = state.currentSlide;
    if (!sl) return;
    sl.notes = ta.value;
    markDirty();
    // Keep the inspector's Notes field (if open) in step.
    const insTa = $('i-notes');
    if (insTa && insTa !== document.activeElement) insTa.value = ta.value;
  };

  if (grip) {
    grip.addEventListener('mousedown', e => {
      if (collapsed) return;
      e.preventDefault();
      grip.classList.add('dragging');
      const startY = e.clientY;
      const startH = height;
      const onMove = ev => {
        // Drag up grows the pane (notes are anchored to the bottom).
        let h = startH + (startY - ev.clientY);
        h = Math.max(MIN_H, Math.min(MAX_H, h));
        height = h;
        area.style.setProperty('--notes-h', h + 'px');
        fitCanvasRAF();
      };
      const onUp = () => {
        document.removeEventListener('mousemove', onMove);
        document.removeEventListener('mouseup', onUp);
        grip.classList.remove('dragging');
        try { localStorage.setItem(HEIGHT_KEY, String(height)); } catch {}
      };
      document.addEventListener('mousemove', onMove);
      document.addEventListener('mouseup', onUp);
    });
    // Double-click the grip resets to the default height.
    grip.addEventListener('dblclick', () => {
      height = 170;
      try { localStorage.setItem(HEIGHT_KEY, String(height)); } catch {}
      apply();
    });
  }

  apply();
  applyFont();
  renderNotesPane();
}

function fitCanvas() {
  if (!state.deck) return;
  const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
  // Keep the rail thumbnails' box at the deck's aspect ratio (not a fixed
  // 16:9) so 4:3 / A4 / 21:9 decks render thumbnails without letterboxing.
  document.documentElement.style.setProperty('--thumb-aspect', `${cw} / ${ch}`);
  const scaler = $('canvas-scaler');
  scaler.style.width = cw + 'px';
  scaler.style.height = ch + 'px';
  // Measure the stage, not the whole canvas-area: the stage stops above the
  // speaker-notes pane (its bottom is offset by --notes-h), so the slide
  // scales into the space that's actually left for it. The scaler is
  // absolutely positioned inside .canvas-stage (its offset parent), so its
  // left/top are relative to the stage's box.
  const box = document.querySelector('.canvas-stage') || $('canvas-area');
  const aw = Math.max(0, box.clientWidth - 32), ah = Math.max(0, box.clientHeight - 32);
  const s = Math.max(0.05, Math.min(aw / cw, ah / ch));
  state.scale = s;
  scaler.style.transform = `scale(${s})`;
  scaler.style.position = 'absolute';
  scaler.style.left = ((box.clientWidth - cw * s) / 2) + 'px';
  scaler.style.top  = ((box.clientHeight - ch * s) / 2) + 'px';
}

// fitCanvasRAF coalesces fitCanvas onto the next frame for continuous inputs
// (window resize, splitter and notes-pane drags): fitCanvas reads the stage
// size, which forces a layout right after the drag's own style write.
let _fitRAF = 0;
function fitCanvasRAF() {
  if (_fitRAF) return;
  _fitRAF = requestAnimationFrame(() => { _fitRAF = 0; fitCanvas(); });
}

// ---------- Keys ----------

function onKeyDown(e) {
  // Esc inside the cell-markdown textarea exits the cell editor.
  if (e.key === 'Escape' && state.activeCell &&
      e.target && e.target.id === 'cell-md') {
    e.preventDefault();
    clearActiveCell();
    return;
  }
  if (e.target.matches('input, textarea, [contenteditable=true]')) return;
  // Esc with no input focus exits the active cell editor or container-cell
  // (in addition to deselecting elements via the existing handler below).
  if (e.key === 'Escape' && state.activeCell) {
    e.preventDefault();
    clearActiveCell();
    return;
  }
  if (e.key === 'Escape' && state.activeContainerCell) {
    e.preventDefault();
    exitActiveContainerCell();
    return;
  }
  if (e.key === 'Escape' && !state.selectedIDs.size && window.Timeline && Timeline.exitMoment()) {
    e.preventDefault();
    return;
  }
  const cmd = e.metaKey || e.ctrlKey;
  if (cmd && e.key.toLowerCase() === 's') {
    e.preventDefault(); saveNow(); return;
  }
  if (cmd && !e.shiftKey && e.key.toLowerCase() === 'z') {
    e.preventDefault(); undo(); return;
  }
  if ((cmd && e.shiftKey && e.key.toLowerCase() === 'z') ||
      (cmd && e.key.toLowerCase() === 'y')) {
    e.preventDefault(); redo(); return;
  }
  if (cmd && e.key.toLowerCase() === 'c' && state.selectedIDs.size) {
    e.preventDefault(); copySelection(); return;
  }
  if (cmd && e.key.toLowerCase() === 'x' && state.selectedIDs.size) {
    e.preventDefault(); cutSelection(); return;
  }
  // Group / ungroup
  if (cmd && !e.shiftKey && e.key.toLowerCase() === 'g' && state.selectedIDs.size > 1) {
    e.preventDefault(); groupSelection(); return;
  }
  if (cmd && e.shiftKey && e.key.toLowerCase() === 'g' && state.selectedIDs.size) {
    e.preventDefault(); ungroupSelection(); return;
  }
  // Cmd/Ctrl-V is handled by the window 'paste' listener so that we get
  // access to ClipboardEvent.clipboardData (needed for image data).
  // Fallback path for browsers where the paste event doesn't fire on body:
  // if no paste event arrives within 50 ms, run text-only fallback.
  if (cmd && e.key.toLowerCase() === 'v') {
    pasteAttempted = true;
    setTimeout(() => {
      if (pasteAttempted) {
        pasteAttempted = false;
        pasteFromClipboard();
      }
    }, 50);
    return;
  }
  if (cmd && e.key.toLowerCase() === 'd' && state.selectedIDs.size) {
    e.preventDefault();
    duplicateSelection();
    return;
  }
  if (state.selectedIDs.size) {
    const group = allElements()
      .filter(x => state.selectedIDs.has(x.el.id))
      .map(x => x.el);
    if (!group.length) return;
    const step = e.shiftKey ? 10 : 1;
    // Position-locked elements ignore arrow-key nudge — same rule as drag.
    const movable = group.filter(g => !g.lockPosition);
    let handled = true;
    // Structural changes (delete) snapshot history so they can be undone;
    // nudges keep their long-standing markDirty-only behavior.
    let structural = false;
    switch (e.key) {
      case 'ArrowLeft':  movable.forEach(g => nudgeEl(g, -step, 0)); break;
      case 'ArrowRight': movable.forEach(g => nudgeEl(g,  step, 0)); break;
      case 'ArrowUp':    movable.forEach(g => nudgeEl(g, 0, -step)); break;
      case 'ArrowDown':  movable.forEach(g => nudgeEl(g, 0,  step)); break;
      case 'Delete':
      case 'Backspace':
        removeElementsByID(state.selectedIDs);
        selectOnly(null);
        structural = true;
        break;
      case 'Escape':
        selectOnly(null);
        break;
      default: handled = false;
    }
    if (handled) {
      e.preventDefault();
      if (structural) commitDirty();
      else markDirty();
      renderCanvas();
      renderInspector();
    }
  }
}

// ---------- Toolbar wiring ----------

// Dynamic file monitoring for code elements. Skipped while the tab is hidden,
// and a tick is skipped while the previous one's fetches are still in flight
// (a slow tunnel must not pile up one request per element every 2s).
let dynCodePollBusy = false;
setInterval(() => {
  if (document.hidden || dynCodePollBusy || !state.currentSlide) return;
  const dynCodes = state.currentSlide.elements.filter(e => e.type === 'code' && e.content?.dynamic && e.content?.file);
  if (!dynCodes.length) return;

  dynCodePollBusy = true;
  Promise.allSettled(dynCodes.map(el => {
    const slideID = state.currentSlide && state.currentSlide.id;
    const fetchP = el.content.fromTerminalId && slideID
      ? api.terminalFile(slideID, el.content.fromTerminalId, el.content.file)
      : api.file(el.content.file);
    return fetchP.then(text => {
      const node = document.querySelector(`.el[data-id="${el.id}"] code`);
      if (!node) return;

      let lines = text.split('\n');
      let start = (el.content.startLine || 1) - 1;
      if (start < 0) start = 0;
      let newText = '';
      if (start < lines.length) {
        let end = lines.length;
        if (el.content.lines > 0 && start + el.content.lines < end) {
          end = start + el.content.lines;
        }
        newText = lines.slice(start, end).join('\n');
      }

      if (node.textContent !== newText && node.textContent !== 'Loading...') {
        node.textContent = newText;
        if (window.Prism) Prism.highlightElement(node);
      }
    });
  })).finally(() => { dynCodePollBusy = false; });
}, 2000);

window.addEventListener('DOMContentLoaded', () => {
  $('btn-add').onclick = () => addSlideAfter(state.currentSlide && state.currentSlide.id, $('btn-add'));
  $('btn-undo').onclick = undo;
  $('btn-redo').onclick = redo;
  updateHistoryButtons(); // start disabled until a slide loads / edits happen
  $('btn-theme').onclick = toggleTheme;
  $('btn-assets').onclick = () => openAssetPicker({ mode: 'manage' });
  // Toolbar dropdowns (Arrange, Insert pickers, Present, Export, ⋯) are
  // exclusive: opening one closes the others, and any click outside closes
  // them all. An item click closes its menu too (the click bubbles to document).
  const closeToolbarMenus = () =>
    document.querySelectorAll('.toolbar .open').forEach(m => m.classList.remove('open'));
  const toggleToolbarMenu = (m, e) => {
    e.stopPropagation();
    const open = m.classList.contains('open');
    closeToolbarMenus();
    if (!open) openToolbarMenu(m);
  };
  document.addEventListener('click', closeToolbarMenus);
  const presentMenu = $('present-menu');
  $('btn-present').onclick = e => toggleToolbarMenu(presentMenu, e);
  // Export dropdown: route each item.
  const exportMenu = $('export-menu');
  $('btn-export').onclick = e => toggleToolbarMenu(exportMenu, e);
  exportMenu.querySelectorAll('[data-export]').forEach(b => {
    b.onclick = () => {
      exportMenu.classList.remove('open');
      switch (b.dataset.export) {
        case 'pdf':         downloadPDF(); break;
        case 'pdf-slim':    downloadPDFSlim(); break;
        case 'pdf-compact': downloadPDFCompact(); break;
        case 'pdf-range':   downloadPDFRange(); break;
        case 'png-current': downloadPNGCurrent(); break;
        case 'png':         downloadPNG(); break;
        case 'html':        downloadHTML(); break;
        case 'archive':     downloadArchive(); break;
      }
    };
  });
  // ⋯ menu: panels (Keys, History), theme, cache clearing. The panel
  // and theme buttons keep their own handlers (wired by their init code).
  const moreMenu = $('more-menu');
  $('btn-more').onclick = e => toggleToolbarMenu(moreMenu, e);
  moreMenu.querySelectorAll('[data-clear]').forEach(b => {
    b.onclick = () => {
      switch (b.dataset.clear) {
        case 'history':  clearHistory(); break;
        case 'terminal': clearTerminalCache(); break;
      }
    };
  });
  // Restore theme preference.
  if (localStorage.getItem('slides.theme') === 'light') document.body.classList.add('light');
  $('deck-title').oninput = markDirty;
  wireAssetModal();
  wirePanelResize();

  // add-element menu + toolbar quick-add buttons (Text / Image / Shape / Table)
  const menu = $('add-menu');
  const closeAddMenus = closeToolbarMenus;
  const toggleMenu = m => { const open = m.classList.contains('open'); closeToolbarMenus(); if (!open) openToolbarMenu(m); };
  $('btn-add-el').onclick = e => { e.stopPropagation(); toggleMenu(menu); };
  menu.querySelectorAll('[data-add]').forEach(b => {
    b.onclick = () => { addElement(b.dataset.add); closeAddMenus(); };
  });
  // Quick-add buttons sit directly in the toolbar (not inside a dropdown).
  document.querySelectorAll('.toolbar > .quick-add[data-add]').forEach(b => {
    b.onclick = () => addElement(b.dataset.add);
  });
  // Shape quick-pick: a grid of shape-preview thumbnails; clicking one creates
  // a shape element of that variant immediately.
  const shapeMenu = $('shape-menu');
  const shapeList = $('shape-picker-list');
  shapeList.innerHTML = SHAPE_TYPES.map(([v, label]) =>
    `<button type="button" data-shape="${v}" title="${escAttr(label)}">${shapePreviewSVG(v)}</button>`).join('');
  $('btn-add-shape').onclick = e => { e.stopPropagation(); toggleMenu(shapeMenu); };
  shapeList.querySelectorAll('[data-shape]').forEach(b => {
    b.onclick = () => { addElement('shape', { shape: b.dataset.shape }); closeAddMenus(); };
  });
  // Table size picker: hover the grid to choose rows × columns, click to insert.
  const tableMenu = $('table-menu');
  const TG_COLS = 10, TG_ROWS = 8;
  const tgrid = $('table-grid');
  const tglabel = $('table-grid-label');
  tgrid.style.gridTemplateColumns = `repeat(${TG_COLS}, 16px)`;
  let tgHTML = '';
  for (let r = 1; r <= TG_ROWS; r++)
    for (let c = 1; c <= TG_COLS; c++)
      tgHTML += `<div class="tg-cell" data-r="${r}" data-c="${c}"></div>`;
  tgrid.innerHTML = tgHTML;
  const tgCells = tgrid.querySelectorAll('.tg-cell');
  const tgHighlight = (r, c) => {
    tgCells.forEach(cell => cell.classList.toggle('on', +cell.dataset.r <= r && +cell.dataset.c <= c));
    tglabel.textContent = r && c ? `${c} × ${r}` : 'Pick size';
  };
  tgrid.addEventListener('mouseover', e => {
    const cell = e.target.closest('.tg-cell');
    if (cell) tgHighlight(+cell.dataset.r, +cell.dataset.c);
  });
  tgrid.addEventListener('mouseleave', () => tgHighlight(0, 0));
  tgrid.addEventListener('click', e => {
    const cell = e.target.closest('.tg-cell');
    if (!cell) return;
    addElement('table', { rows: +cell.dataset.r, cols: +cell.dataset.c });
    closeAddMenus();
  });
  $('btn-add-table').onclick = e => { e.stopPropagation(); tgHighlight(0, 0); toggleMenu(tableMenu); };
  document.addEventListener('click', closeAddMenus);
  $('btn-arrange').onclick = e => { e.stopPropagation(); toggleMenu($('arrange-menu')); };
  $('align-bar').querySelectorAll('button[data-align]').forEach(b => {
    b.onclick = () => alignSelection(b.dataset.align);
  });
  $('btn-group').onclick = groupSelection;
  $('btn-ungroup').onclick = ungroupSelection;
  if ($('btn-play')) $('btn-play').onclick = playSlideSequence;
  if ($('btn-stop')) $('btn-stop').onclick = stopSlidePreview;
  if ($('btn-end-state')) {
    $('btn-end-state').checked = state.showEndState;
    $('btn-end-state').onchange = () => {
      state.showEndState = $('btn-end-state').checked;
      if (state.showEndState && window.timelineState) timelineState.playhead = null;
      localStorage.setItem('slides.showEndState', state.showEndState ? '1' : '0');
      renderCanvas();
    };
  }
  if ($('btn-actions')) $('btn-actions').onclick = openTimeline;
  initKeybindingsPanel();
  initDeckPanel();
  initHistoryPanel();
  initNotesPane();
  wireContextMenus();
  boot();
});

// ---------- helpers ----------

function uiConfirm(title, msg, okText = 'OK') {
  return new Promise(resolve => {
    const m = $('confirm-modal');
    $('confirm-title').textContent = title;
    $('confirm-msg').textContent = msg;
    const btnOk = $('confirm-ok');
    btnOk.textContent = okText;
    m.hidden = false;

    let cleanup = null;

    function finish(res) {
      if (cleanup) cleanup();
      m.hidden = true;
      resolve(res);
    }

    function onOk() { finish(true); }
    function onCancel() { finish(false); }
    function onKey(e) {
      if (e.key === 'Escape') { e.preventDefault(); finish(false); }
      if (e.key === 'Enter') { e.preventDefault(); finish(true); }
    }

    btnOk.onclick = onOk;
    $('confirm-cancel').onclick = onCancel;
    m.querySelector('.modal-backdrop').onclick = onCancel;
    document.addEventListener('keydown', onKey);

    cleanup = () => {
      document.removeEventListener('keydown', onKey);
    };

    btnOk.focus();
  });
}

// askEmailModal pops the welcome modal and resolves with a valid email.
// Used in --no-admin mode for the presence/Gravatar identity. Closing the
// modal isn't allowed (no cancel button, Escape disabled) — boot needs an
// answer before it can continue.
function askEmailModal(prefill = '') {
  return new Promise(resolve => {
    const m = $('email-modal');
    const input = $('email-input');
    const err = $('email-err');
    const okBtn = $('email-ok');
    input.value = prefill;
    err.textContent = '';
    m.hidden = false;
    setTimeout(() => input.focus(), 30);

    function trySubmit() {
      const v = input.value.trim().toLowerCase();
      if (!/^\S+@\S+\.\S+$/.test(v)) {
        err.textContent = 'Please enter a valid email address.';
        input.focus();
        return;
      }
      cleanup();
      m.hidden = true;
      resolve(v);
    }
    function onKey(e) {
      if (e.key === 'Enter') { e.preventDefault(); trySubmit(); }
      // Escape ignored on purpose — the user must enter a name.
    }
    function cleanup() {
      okBtn.onclick = null;
      input.onkeydown = null;
      document.removeEventListener('keydown', onKey);
    }

    okBtn.onclick = trySubmit;
    input.onkeydown = onKey;
    document.addEventListener('keydown', onKey);
  });
}

// askPageRange pops the PDF page-range modal and resolves with the trimmed spec
// string (possibly "" = whole deck) or null if cancelled. Mirrors uiConfirm's
// promise/cleanup shape. Validation is light — the server is the authority on
// what the spec selects — but obviously bad input is rejected with a hint
// rather than silently exporting the whole deck.
function askPageRange() {
  return new Promise(resolve => {
    const m = $('range-modal');
    const input = $('range-input');
    const err = $('range-err');
    const okBtn = $('range-ok');
    const cancelBtn = $('range-cancel');
    input.value = '';
    err.textContent = '';
    m.hidden = false;
    setTimeout(() => input.focus(), 30);

    let cleanup = null;
    function finish(res) { if (cleanup) cleanup(); m.hidden = true; resolve(res); }
    function onOk() {
      const v = input.value.trim();
      if (v && !/^[0-9,\-\s]+$/.test(v)) {
        err.textContent = 'Use only numbers, commas and dashes, e.g. 2-5, 1,3,7-9.';
        input.focus();
        return;
      }
      finish(v);
    }
    function onCancel() { finish(null); }
    function onKey(e) {
      if (e.key === 'Escape') { e.preventDefault(); onCancel(); }
      if (e.key === 'Enter') { e.preventDefault(); onOk(); }
    }
    okBtn.onclick = onOk;
    cancelBtn.onclick = onCancel;
    m.querySelector('.modal-backdrop').onclick = onCancel;
    document.addEventListener('keydown', onKey);
    cleanup = () => {
      okBtn.onclick = null;
      cancelBtn.onclick = null;
      document.removeEventListener('keydown', onKey);
    };
  });
}

async function deleteAsset(a) {
  // Find out how many slides reference it so the confirm prompt is honest.
  let refs = 0;
  try {
    const r = await fetch('/api/asset/refs?name=' + encodeURIComponent(a.name));
    if (r.ok) refs = (await r.json()).refs || 0;
  } catch (_) {}
  const msg = refs > 0
    ? `Are you sure you want to delete ${a.name}?\n\nThis asset is referenced by ${refs} slide${refs === 1 ? '' : 's'}. Those references will be cleared (images will become empty placeholders).`
    : `Are you sure you want to delete ${a.name}?`;

  if (!(await uiConfirm('Delete Asset', msg, 'Delete'))) return;

  const res = await af('/api/asset?name=' + encodeURIComponent(a.name), { method: 'DELETE' });
  if (!res.ok && res.status !== 404) {
    alert('Delete failed: ' + (await res.text()));
    return;
  }
  let updatedSlides = 0;
  if (res.ok && res.status !== 204) {
    try { updatedSlides = (await res.json()).updatedSlides || 0; } catch (_) {}
  }
  if (assetPicker.selected === a.path) {
    assetPicker.selected = null;
    $('asset-pick').disabled = true;
  }
  if (updatedSlides > 0) {
    if (state.currentID) {
      state.currentSlide = await api.slide(state.currentID);
      state.currentSlideVersion = state.currentSlide.version || 0;
      resetHistoryToCurrent();
      renderCanvas();
      renderInspector();
    }
    await refreshThumbs();
  }
  await refreshAssets();
}

async function startRenameAsset(a) {
  const proposed = prompt('Rename asset', a.name);
  if (proposed === null) return; // cancelled
  const next = proposed.trim();
  if (!next || next === a.name) return;
  if (!/^[A-Za-z0-9._\-\/]+$/.test(next)) {
    alert('Invalid name. Only letters, digits, dot, dash, underscore, and forward slash are allowed.');
    return;
  }
  const res = await af('/api/asset/rename', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ from: a.name, to: next }),
  });
  if (!res.ok) {
    const msg = await res.text();
    alert('Rename failed: ' + msg);
    return;
  }
  const result = await res.json();
  // If anything in the editor's in-memory state references the old path,
  // refresh the current slide and thumbs.
  if (result.updatedSlides > 0) {
    if (state.currentID) {
      state.currentSlide = await api.slide(state.currentID);
      state.currentSlideVersion = state.currentSlide.version || 0;
      resetHistoryToCurrent();
      renderCanvas();
      renderInspector();
    }
    await refreshThumbs();
  }
  // Track the picker selection through the rename.
  if (assetPicker.selected === 'assets/' + a.name) {
    assetPicker.selected = result.path;
  }
  await refreshAssets();
}

function wireAssetModal() {
  $('asset-modal-close').onclick = () => closeAssetPicker(null);
  $('asset-cancel').onclick = () => closeAssetPicker(null);
  $('asset-pick').onclick = () => {
    if (assetPicker.selectedItem) closeAssetPicker(assetPicker.source.resolveValue(assetPicker.selectedItem));
  };
  $('asset-modal').querySelector('.modal-backdrop').onclick = () => closeAssetPicker(null);

  const folderBtn = $('asset-new-folder');
  const folderForm = $('asset-folder-form');
  const folderName = $('asset-folder-name');

  folderBtn.onclick = () => {
    folderBtn.style.display = 'none';
    folderForm.style.display = 'flex';
    folderName.value = '';
    folderName.focus();
  };

  $('asset-folder-cancel').onclick = () => {
    folderForm.style.display = 'none';
    folderBtn.style.display = 'inline-block';
  };

  $('asset-folder-create').onclick = async () => {
    const clean = folderName.value.trim();
    if (!clean) {
      folderName.focus();
      return;
    }

    let path = clean;
    if (assetPicker.currentPath) {
      path = assetPicker.currentPath + '/' + clean;
    }

    const res = await af('/api/asset/folder', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: path }),
    });

    if (!res.ok) {
      alert('Failed to create folder: ' + await res.text());
      return;
    }

    folderForm.style.display = 'none';
    folderBtn.style.display = 'inline-block';
    await refreshAssets();
  };

  folderName.addEventListener('keydown', e => {
    if (e.key === 'Enter') {
      e.preventDefault();
      $('asset-folder-create').click();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      $('asset-folder-cancel').click();
    }
  });

  document.addEventListener('keydown', e => {
    if (assetPicker.open && e.key === 'Escape') {
      e.preventDefault();
      closeAssetPicker(null);
    }
  });
  // Upload from inside the modal.
  $('asset-upload').onchange = async e => {
    if (!assetPicker.source.manage) return;
    const files = [...e.target.files];
    e.target.value = '';
    if (!files.length) return;
    let firstPath = null;
    for (const f of files) {
      const p = await uploadFile(f, assetPicker.currentPath);
      if (p && !firstPath) firstPath = p;
    }
    await refreshAssets();
    if (firstPath && assetPicker.mode === 'pick') {
      assetPicker.selected = firstPath;
      assetPicker.selectedItem = assetPicker.assets.find(a => a.path === firstPath) || null;
      $('asset-pick').disabled = false;
      renderAssetGrid();
    }
  };
  // Drop files onto the modal body (uploads — assets source only).
  const body = $('asset-grid');
  ['dragenter', 'dragover'].forEach(ev => body.addEventListener(ev, e => {
    if (assetPicker.source.manage && e.dataTransfer?.types?.includes('Files')) {
      e.preventDefault();
      body.classList.add('drag-target');
    }
  }));
  ['dragleave', 'drop'].forEach(ev => body.addEventListener(ev, () => body.classList.remove('drag-target')));
  body.addEventListener('drop', async e => {
    if (!assetPicker.source.manage || !e.dataTransfer?.files?.length) return;
    e.preventDefault();
    for (const f of e.dataTransfer.files) await uploadFile(f, assetPicker.currentPath);
    await refreshAssets();
  });
}

function toggleTheme() {
  document.body.classList.toggle('light');
  localStorage.setItem('slides.theme', document.body.classList.contains('light') ? 'light' : 'dark');
}

function escAttr(s) { return String(s).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c])); }
function escHTML(s) { return String(s).replace(/[&<>]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;' }[c])); }
// Mirror render/render.go sanitizeCustomCSS: strip attribute-escape chars and
// guarantee a trailing `;` so the next style segment can't merge into the last
// declaration. Declarations only — selectors / @-rules are not supported.
function sanitizeCustomCSS(s) {
  s = String(s || '').trim();
  if (!s) return '';
  s = s.replace(/["<>]/g, '');
  if (!s.endsWith(';')) s += ';';
  return s;
}
function cap(s) { return s ? s[0].toUpperCase() + s.slice(1) : s; }

// Build a <select> listing every code element on the current slide. Each
// option's value is the element's id; the label is a short preview of the
// source plus a 6-char id chip so duplicates are still distinguishable.
function terminalElementPickerHTML(id, selectedID) {
  const sl = state.currentSlide;
  const terms = sl ? sl.elements.filter(e => e.type === 'terminal') : [];
  let opts = `<option value="" ${!selectedID ? 'selected' : ''}>(none)</option>`;
  for (const e of terms) {
    const c = e.content || {};
    const cmd = (c.command || '').trim();
    const firstLine = cmd.split('\n')[0] || '';
    const preview = firstLine.length > 40 ? firstLine.slice(0, 40) + '…' : firstLine;
    const shortID = (e.id || '').slice(0, 6);
    const tag = c.useTmp ? ' [tmp]' : '';
    const label = `${shortID}${tag} — ${preview || '(empty)'}`;
    opts += `<option value="${escAttr(e.id)}" ${e.id === selectedID ? 'selected' : ''}>${escHTML(label)}</option>`;
  }
  if (selectedID && !terms.some(e => e.id === selectedID)) {
    opts += `<option value="${escAttr(selectedID)}" selected>${escHTML(selectedID)} (not on this slide)</option>`;
  }
  return `<select id="${id}" style="width:100%">${opts}</select>`;
}

function codeElementPickerHTML(id, selectedID) {
  const sl = state.currentSlide;
  const codes = sl ? sl.elements.filter(e => e.type === 'code') : [];
  let opts = `<option value="" ${!selectedID ? 'selected' : ''}>(none)</option>`;
  for (const e of codes) {
    const c = e.content || {};
    const src = (c.source || c.file || '').trim();
    const firstLine = src.split('\n')[0] || '';
    const preview = firstLine.length > 40 ? firstLine.slice(0, 40) + '…' : firstLine;
    const shortID = (e.id || '').slice(0, 6);
    const lang = c.language ? ` [${c.language}]` : '';
    const label = `${shortID}${lang} — ${preview || '(empty)'}`;
    opts += `<option value="${escAttr(e.id)}" ${e.id === selectedID ? 'selected' : ''}>${escHTML(label)}</option>`;
  }
  // If selectedID points to a code element that's not on this slide, keep it
  // visible so we don't silently drop the reference on render.
  if (selectedID && !codes.some(e => e.id === selectedID)) {
    opts += `<option value="${escAttr(selectedID)}" selected>${escHTML(selectedID)} (not on this slide)</option>`;
  }
  return `<select id="${id}" style="width:100%">${opts}</select>`;
}

// Font picker options, grouped. "Embedded" fonts ship with the app (see
// ui/static/fonts.css + ui/static/fonts/*.woff2): they render identically in
// editor, viewer and PDF/PNG export on every OS, and cover latin-ext (Croatian
// č ć ž š đ …). "System" fonts depend on what the viewer's machine has
// installed, so they are NOT WYSIWYG across machines and will fall back at
// export time — kept for convenience but separated so the distinction is clear.
const FONT_PICKER_GROUPS = [
  { label: 'Embedded (export-safe)', options: [
    { value: "'Inter', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif", label: 'Inter' },
    { value: "'Roboto', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif", label: 'Roboto' },
    { value: "'Open Sans', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif", label: 'Open Sans' },
    { value: "'Noto Sans', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif", label: 'Noto Sans' },
    { value: "'Albert Sans', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif", label: 'Albert Sans' },
    { value: "'Liberation Sans', Arial, Helvetica, sans-serif", label: 'Liberation Sans (Arial)' },
    { value: "'Liberation Mono', ui-monospace, SFMono-Regular, Menlo, monospace", label: 'Liberation Mono' },
  ]},
  { label: 'System (not export-safe)', options: [
    { value: "-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif", label: 'System Sans-serif' },
    { value: "Georgia, 'Times New Roman', Times, serif", label: 'System Serif' },
    { value: "ui-monospace, SFMono-Regular, Menlo, monospace", label: 'System Monospace' },
    { value: "Arial, Helvetica, sans-serif", label: 'Arial' },
    { value: "'Courier New', Courier, monospace", label: 'Courier New' },
    { value: "'Comic Sans MS', 'Comic Sans', cursive", label: 'Comic Sans' },
    { value: "Impact, fantasy", label: 'Impact' },
  ]},
];

// Flat list of every preset value, derived from the groups so it can never
// drift out of sync with what the dropdown actually offers.
const FONT_PICKER_VALUES = FONT_PICKER_GROUPS.flatMap(g => g.options.map(o => o.value));

// The two "(default)" targets, by context. fontFamilyPickerHTML appends
// " (default)" to whichever option matches, so text-like elements mark Inter
// and monospace elements (code, terminal) mark Liberation Mono — instead of a
// single hard-coded label that's wrong half the time. Must match the option
// values above verbatim.
const FONT_PICKER_DEFAULT_TEXT = "'Inter', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif";
const FONT_PICKER_DEFAULT_MONO = "'Liberation Mono', ui-monospace, SFMono-Regular, Menlo, monospace";

// `defaultValue` is the font the element falls back to when unset — the option
// matching it gets " (default)" appended. Text-like pickers pass Inter (the
// implicit default); code/terminal pickers pass Liberation Mono. This keeps the
// "(default)" marker honest per context instead of hard-coding it on Inter,
// which is wrong for monospace elements.
function fontFamilyPickerHTML(id, val, defaultValue = FONT_PICKER_DEFAULT_TEXT) {
  const isPreset = !val || FONT_PICKER_VALUES.includes(val);
  const groups = FONT_PICKER_GROUPS.map(g => `
      <optgroup label="${escAttr(g.label)}">
        ${g.options.map(o => {
          const label = o.value === defaultValue ? o.label + ' (default)' : o.label;
          return `<option value="${escAttr(o.value)}" ${val === o.value ? 'selected' : ''}>${escHTML(label)}</option>`;
        }).join('')}
      </optgroup>`).join('');

  return `
    <select id="${id}-sel" style="width:100%">
      <option value="" ${!val ? 'selected' : ''}>Default</option>
      ${groups}
      <option value="custom" ${!isPreset ? 'selected' : ''}>Custom…</option>
    </select>
    <input type="text" id="${id}" value="${escAttr(val || '')}" placeholder="Type font name..." style="display:${!isPreset ? 'block' : 'none'}; margin-top:4px; width:100%">
  `;
}

function wireFontFamilyPicker(id, onChange) {
  const sel = document.getElementById(id + '-sel');
  const inp = document.getElementById(id);
  if (!sel || !inp) return;
  sel.onchange = () => {
    if (sel.value === 'custom') {
      inp.style.display = 'block';
      inp.focus();
    } else {
      inp.style.display = 'none';
      inp.value = sel.value;
      onChange(sel.value);
    }
  };
  inp.oninput = () => {
    onChange(inp.value);
  };
}

function colorPickerHTML(id, value, placeholder = '', listID = '', emptyHex = '#ffffff') {
  // emptyHex controls the swatch shown when `value` is empty. Default is
  // white, which matches the rest of the editor. Callers that want the
  // swatch to reflect an inherited / effective color (e.g. math falls
  // through to the deck theme color when unset) can pass it explicitly
  // so the swatch matches what the user actually sees on screen.
  let hexValue = (emptyHex && /^#[0-9a-fA-F]{6}$/.test(emptyHex)) ? emptyHex.toLowerCase() : '#ffffff';
  if (value && /^#[0-9a-fA-F]{6}$/.test(value)) {
    hexValue = value.toLowerCase();
  } else if (value && /^#[0-9a-fA-F]{3}$/.test(value)) {
    const r = value[1], g = value[2], b = value[3];
    hexValue = `#${r}${r}${g}${g}${b}${b}`.toLowerCase();
  }
  return `
    <div class="inline-color">
      <input type="text" id="${id}" value="${escAttr(value || '')}" placeholder="${escAttr(placeholder)}" ${listID ? `list="${listID}"` : ''}>
      <input type="color" id="${id}-cp" value="${hexValue}">
    </div>
  `;
}

function wireColorPicker(id, onInput) {
  const txt = $(id);
  const cp = $(id + '-cp');
  if (!txt || !cp) return;

  txt.oninput = () => {
    const val = txt.value;
    if (/^#[0-9a-fA-F]{6}$/.test(val)) {
      cp.value = val.toLowerCase();
    } else if (/^#[0-9a-fA-F]{3}$/.test(val)) {
      const r = val[1], g = val[2], b = val[3];
      cp.value = `#${r}${r}${g}${g}${b}${b}`.toLowerCase();
    }
    onInput(val);
  };

  cp.oninput = () => {
    txt.value = cp.value;
    onInput(cp.value);
  };
}
