// Editor state. One slide loaded at a time — proves per-slide independence.
const state = {
  deck: null,
  slideIDs: [],
  slideTitles: {},
  thumbHTML: {},        // id -> server-rendered html (for thumbs)
  currentID: null,
  currentSlide: null,
  selectedElID: null,         // primary (last-clicked) selection — drives inspector
  selectedIDs: new Set(),     // full multi-selection (always contains selectedElID)
  scale: 1,             // editor canvas scale
  dirty: false,
  saveTimer: null,
  history: { stack: [], cursor: -1 }, // per-slide undo stack; reset on slide select
  clipboard: null,      // last-copied element (in-process)
};

const HISTORY_MAX = 100;
const SNAP_DIST = 8;  // canvas-px tolerance for snap

// ---------- History ----------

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
}

function popHistoryIfUnchanged() {
  // Called after a no-op drag. Drop the snapshot we pushed at startDrag.
  const h = state.history;
  if (h.cursor === h.stack.length - 1 && h.stack.length > 0) {
    h.stack.pop();
    h.cursor = h.stack.length - 1;
  }
}

function commitDirty() {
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
}

function resetHistoryToCurrent() {
  state.history = { stack: [JSON.stringify(state.currentSlide)], cursor: 0 };
}

function undo() {
  const h = state.history;
  if (h.cursor <= 0) return;
  h.cursor -= 1;
  applyHistorySnapshot(h.stack[h.cursor]);
}

function redo() {
  const h = state.history;
  if (h.cursor >= h.stack.length - 1) return;
  h.cursor += 1;
  applyHistorySnapshot(h.stack[h.cursor]);
}

function applyHistorySnapshot(snap) {
  state.currentSlide = JSON.parse(snap);
  // Drop selections that no longer reference live elements.
  const ids = new Set(state.currentSlide.elements.map(x => x.id));
  state.selectedIDs = new Set([...state.selectedIDs].filter(id => ids.has(id)));
  if (!ids.has(state.selectedElID)) {
    state.selectedElID = state.selectedIDs.size ? [...state.selectedIDs][0] : null;
  }
  markDirty();
  renderCanvas();
  renderInspector();
}

const $ = id => document.getElementById(id);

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
// openAssetPicker({mode}) — mode: 'pick' returns a path string or null;
// mode: 'manage' resolves to null (browser only). Single instance, the modal
// element lives in editor.html.
const assetPicker = {
  open: false,
  mode: 'manage',
  accept: null,           // 'image' to filter to images; null = all
  selected: null,         // currently-highlighted asset path
  resolve: null,
  assets: [],
  currentPath: '',
};

function openAssetPicker({ mode = 'pick', accept = null } = {}) {
  return new Promise(resolve => {
    assetPicker.open = true;
    assetPicker.mode = mode;
    assetPicker.accept = accept;
    assetPicker.selected = null;
    assetPicker.resolve = resolve;
    $('asset-modal').hidden = false;
    $('asset-modal-title').textContent = mode === 'pick' ? 'Pick an asset' : 'Assets';
    $('asset-pick').hidden = mode !== 'pick';
    $('asset-pick').disabled = true;
    $('asset-cancel').textContent = mode === 'pick' ? 'Cancel' : 'Close';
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
  const list = await fetch('/api/assets').then(r => r.json());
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
    grid.innerHTML = '<div class="empty-msg">No assets yet — upload above or drop files here.</div>';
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
    if (a.isImage) {
      const img = document.createElement('img');
      img.src = '/' + a.path;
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

    tile.onclick = () => {
      assetPicker.selected = a.path;
      $('asset-pick').disabled = assetPicker.mode !== 'pick';
      renderAssetGrid();
    };
    if (assetPicker.mode === 'pick') {
      tile.ondblclick = () => closeAssetPicker('/' + a.path);
    }
    grid.appendChild(tile);
  }
}

// Per-tab origin ID, attached as X-Slides-Origin to every write so the
// deck-events stream lets us suppress echoes of our own mutations.
const SLIDES_ORIGIN = 'ed-' + Math.random().toString(36).slice(2, 10) +
                       '-' + Date.now().toString(36);

// Authed wrapper: every write/exec call goes through SlidesAuth.authedFetch so
// the bearer token is added and the unlock dialog pops on 401. Also tags the
// request with our origin id.
const af = (input, init = {}) => {
  const headers = new Headers(init.headers || {});
  headers.set('X-Slides-Origin', SLIDES_ORIGIN);
  const next = { ...init, headers };
  return window.SlidesAuth ? SlidesAuth.authedFetch(input, next) : fetch(input, next);
};
const api = {
  file:        path     => fetch('/api/file?path=' + encodeURIComponent(path)).then(r => { if (!r.ok) throw new Error('not found'); return r.text(); }),
  deck:        ()       => fetch('/api/deck').then(r => r.json()),
  putDeck:     d        => af('/api/deck', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(d) }).then(r => r.json()),
  slide:       id       => fetch('/api/slide?id=' + encodeURIComponent(id)).then(r => r.json()),
  putSlide:    sl       => af('/api/slide?id=' + encodeURIComponent(sl.id), { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(sl) }).then(r => r.json()),
  newSlide:    body     => af('/api/slide', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}) }).then(r => r.json()),
  delSlide:    id       => af('/api/slide?id=' + encodeURIComponent(id), { method: 'DELETE' }),
  duplicate:   id       => af('/api/slide/duplicate?id=' + encodeURIComponent(id), { method: 'POST' }).then(r => r.json()),
  move:        (id, to) => af('/api/slide/move', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id, to }) }).then(r => r.json()),
  render:      id       => fetch('/api/slide/render?id=' + encodeURIComponent(id), { method: 'POST' }).then(r => r.text()),
};

// Listen for deck-mutation events from other tabs and refresh accordingly.
// Echoes of our own writes (matching SLIDES_ORIGIN) are dropped; everything
// else triggers a coalesced refresh so a multi-event commit (delete + putDeck)
// only repaints once.
let deckEventSource = null;
let deckRefreshTimer = null;
let pendingRemote = { rail: false, currentID: null };
function ensureDeckEvents() {
  if (deckEventSource) return;
  try {
    deckEventSource = new EventSource('/api/deck/events');
    deckEventSource.addEventListener('deck', e => {
      let payload = null;
      try { payload = JSON.parse(e.data); } catch { return; }
      if (!payload || payload.origin === SLIDES_ORIGIN) return;
      pendingRemote.rail = true;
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
    deckEventSource.onerror = () => { /* browser auto-reconnects */ };
  } catch {}
}

async function applyRemoteDeckChange() {
  const wantRail = pendingRemote.rail;
  const reloadID = pendingRemote.currentID;
  pendingRemote = { rail: false, currentID: null };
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
    } else if (reloadID && !state.dirty && reloadID === state.currentID) {
      // Pull the updated slide content; preserves rail order independent of
      // selection. Skip when the user has unsaved local edits.
      state.currentSlide = await api.slide(reloadID);
      resetHistoryToCurrent();
      renderCanvas();
      renderInspector();
    }
    await refreshThumbs();
  } catch (e) {
    console.warn('remote deck refresh failed', e);
  }
}

// Stream a server-side command via SSE. Calls onLine(text, stream) for every
// stdout/stderr line, onDone(exitCode) at end, onError(message) on transport
// failure. Returns an AbortController so callers can cancel.
function runTerminalCommand(command, cwd, { onLine, onDone, onError } = {}) {
  const ctrl = new AbortController();
  (window.SlidesAuth ? SlidesAuth.authedFetch : fetch)('/api/terminal/run', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ command, cwd: cwd || '' }),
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
  ensureDeckEvents();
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
    await selectSlide(state.slideIDs[0]);
  } else {
    renderRail();
    renderCanvas();
  }
  fitCanvas();
  window.addEventListener('resize', fitCanvas);
  window.addEventListener('beforeunload', e => {
    if (state.dirty) { e.preventDefault(); e.returnValue = ''; }
  });
  document.addEventListener('keydown', onKeyDown);
  window.addEventListener('paste', onPaste);

  // Click-empty-canvas to deselect (or start marquee).
  $('canvas-area').addEventListener('mousedown', e => {
    if (e.target === $('canvas-area') || e.target === $('canvas-scaler') || e.target.classList.contains('canvas-stage')) {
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
        content: { src: '/' + path, fit: 'contain' },
      });
    }
    commitDirty();
    renderCanvas();
    renderInspector();
  });
}

// ---------- Rail ----------

async function refreshThumbs() {
  for (const id of state.slideIDs) {
    try { state.thumbHTML[id] = await api.render(id); }
    catch (e) { console.warn('render', id, e); }
  }
  const list = await fetch('/api/slides').then(r => r.json());
  state.slideTitles = {};
  for (const s of list) state.slideTitles[s.id] = s.title || '';
  renderRail();
}

function renderRail() {
  const rail = $('rail-list');
  rail.innerHTML = '';
  state.slideIDs.forEach((id, i) => {
    const t = document.createElement('div');
    t.className = 'thumb' + (id === state.currentID ? ' active' : '');
    t.draggable = true;
    t.dataset.id = id;
    t.innerHTML = `
      <div class="thumb-num">${i + 1}</div>
      <div class="thumb-actions">
        <button title="Duplicate" data-act="dup">⧉</button>
        <button title="Delete" data-act="del">×</button>
      </div>
      <div class="thumb-frame"></div>
    `;
    const frame = t.querySelector('.thumb-frame');
    frame.innerHTML = state.thumbHTML[id] || '';
    fitThumb(frame);
    renderMermaidsIn(frame);
    t.onclick = ev => {
      if (ev.target.closest('button')) return;
      selectSlide(id);
    };
    t.querySelector('[data-act=dup]').onclick = e => { e.stopPropagation(); duplicate(id); };
    t.querySelector('[data-act=del]').onclick = e => { e.stopPropagation(); deleteSlide(id); };
    wireRailDrag(t);
    rail.appendChild(t);
  });
}

function fitThumb(frame) {
  const inner = frame.querySelector('.slide-canvas');
  if (!inner) return;
  const cw = state.deck.canvas.width;
  const fw = frame.clientWidth || 200;
  inner.style.transform = `scale(${fw / cw})`;
}

function wireRailDrag(el) {
  el.addEventListener('dragstart', e => {
    e.dataTransfer.setData('text/plain', el.dataset.id);
    e.dataTransfer.effectAllowed = 'move';
    el.classList.add('dragging');
  });
  el.addEventListener('dragend', () => {
    el.classList.remove('dragging');
    document.querySelectorAll('.thumb').forEach(x => x.classList.remove('drop-above', 'drop-below'));
  });
  el.addEventListener('dragover', e => {
    e.preventDefault();
    const r = el.getBoundingClientRect();
    const above = e.clientY < r.top + r.height / 2;
    el.classList.toggle('drop-above', above);
    el.classList.toggle('drop-below', !above);
  });
  el.addEventListener('dragleave', () => el.classList.remove('drop-above', 'drop-below'));
  el.addEventListener('drop', async e => {
    e.preventDefault();
    const draggedID = e.dataTransfer.getData('text/plain');
    const targetID = el.dataset.id;
    if (draggedID === targetID) return;
    const r = el.getBoundingClientRect();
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

// ---------- Slide selection / canvas ----------

async function selectSlide(id) {
  state.currentID = id;
  state.currentSlide = await api.slide(id);
  selectOnly(null);
  resetHistoryToCurrent();
  renderRail();
  renderCanvas();
  renderInspector();
}

// Client-side renderer — mirrors render/render.go closely for WYSIWYG.
// When skipFit is true (during drag/resize) we skip layout reflow.
function renderCanvas(skipFit) {
  const scaler = $('canvas-scaler');
  const empty = $('canvas-empty');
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
  scaler.style.background = sl.background?.color || '#ffffff';
  if (sl.background?.image) {
    scaler.style.backgroundImage = `url('${sl.background.image}')`;
    scaler.style.backgroundSize = 'cover';
    scaler.style.backgroundPosition = 'center';
  } else {
    scaler.style.backgroundImage = '';
  }

  // sort by z so handles end up on top of all content
  const els = [...sl.elements].sort((a, b) => (a.z || 0) - (b.z || 0));
  scaler.innerHTML = '';
  for (const el of els) {
    scaler.appendChild(buildElementNode(el));
  }
  if (state.selectedElID) {
    const sel = sl.elements.find(e => e.id === state.selectedElID);
    if (sel) scaler.appendChild(buildHandles(sel));
  }
  // re-attach the guide layer (cleared by innerHTML reset above)
  const guides = document.createElement('div');
  guides.id = 'guide-layer';
  guides.style.position = 'absolute';
  guides.style.inset = '0';
  guides.style.pointerEvents = 'none';
  guides.style.zIndex = 9999;
  scaler.appendChild(guides);
  if (!skipFit) fitCanvas();
}

function buildElementNode(el) {
  const node = document.createElement('div');
  const sel = state.selectedIDs.has(el.id);
  const primary = el.id === state.selectedElID;
  node.className = 'el el-' + el.type + (sel ? ' selected' : '') + (primary && state.selectedIDs.size > 1 ? ' primary' : '');
  node.dataset.id = el.id;
  applyElementStyle(node, el);
  switch (el.type) {
    case 'text':   fillText(node, el);   break;
    case 'image':  fillImage(node, el);  break;
    case 'shape':  fillShape(node, el);  break;
    case 'code':   fillCode(node, el);   break;
    case 'embed':  fillEmbed(node, el);  break;
    case 'url':    fillURL(node, el);    break;
    case 'terminal': fillTerminal(node, el); break;
    case 'mermaid': fillMermaid(node, el); break;
    default:       node.textContent = '[unknown:' + el.type + ']';
  }
  node.addEventListener('mousedown', e => onElementMouseDown(e, el));
  if (el.type === 'text') {
    node.addEventListener('dblclick', e => startTextEdit(e, el));
  }
  return node;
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
}

function fillText(node, el) {
  const c = el.content || {};
  const inner = document.createElement('div');
  inner.className = 'el-text-inner';
  inner.style.width = '100%';
  inner.style.wordWrap = 'break-word';
  inner.style.whiteSpace = 'pre-wrap';
  if (c.fontSize) inner.style.fontSize = c.fontSize;
  if (c.color) inner.style.color = c.color;
  if (c.fontFamily) inner.style.fontFamily = c.fontFamily;
  if (c.bold) inner.style.fontWeight = '700';
  if (c.italic) inner.style.fontStyle = 'italic';

  if (c.isPlaintext) {
    inner.innerHTML = escHTML(c.markdown || '').replace(/\n/g, '<br>');
  } else {
    inner.innerHTML = inlineMd(c.markdown || '');
  }

  node.appendChild(inner);
}

function fillImage(node, el) {
  const c = el.content || {};
  const img = document.createElement('img');
  img.src = c.src || '';
  img.style.width = '100%';
  img.style.height = '100%';
  img.style.objectFit = c.fit || 'contain';
  img.style.display = 'block';
  img.style.pointerEvents = 'none';
  node.appendChild(img);
}

function fillShape(node, el) {
  const c = el.content || {};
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
  shape.setAttribute('fill', c.fill || (c.shape === 'line' ? 'none' : '#cccccc'));
  shape.setAttribute('stroke', c.stroke || (c.shape === 'line' ? '#000' : 'none'));
  shape.setAttribute('stroke-width', String(c.strokeWidth || (c.shape === 'line' ? 2 : 0)));
  svg.appendChild(shape);
  node.appendChild(svg);
}

function fillCode(node, el) {
  const c = el.content || {};
  if (c.name) node.dataset.codeName = c.name;
  if (c.file) node.dataset.file = c.file;
  if (c.startLine) node.dataset.startLine = c.startLine;
  if (c.lines) node.dataset.lines = c.lines;
  if (c.dynamic) node.dataset.dynamic = '1';
  if (c.editable) node.dataset.editable = '1';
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
  pre.style.fontFamily = c.fontFamily || 'ui-monospace, SFMono-Regular, Menlo, monospace';
  if (c.fontSize) pre.style.fontSize = c.fontSize;
  const code = document.createElement('code');
  const lang = c.language || 'plaintext';
  code.className = 'language-' + lang;
  pre.appendChild(code);
  node.appendChild(pre);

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
    }).catch(e => {
      code.textContent = 'Error reading file: ' + e.message;
    });
  } else {
    code.textContent = c.source || '';
    if (window.Prism) Prism.highlightElement(code);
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

let mermaidSeq = 0;
// Process server-rendered mermaid elements (used by rail thumbs which embed
// the same HTML the viewer/print page receives).
function renderMermaidsIn(root) {
  if (!window.mermaid || !root) return;
  const nodes = root.querySelectorAll('.el-mermaid');
  nodes.forEach(node => {
    if (node.dataset.wired) return;
    node.dataset.wired = '1';
    const src = node.querySelector('.el-mermaid-source');
    const host = node.querySelector('.el-mermaid-render');
    if (!src || !host) return;
    renderMermaidInto(host, src.textContent || '', node.dataset.mermaidTheme || 'default');
  });
}

function renderMermaidInto(host, source, theme) {
  if (!window.mermaid) {
    host.textContent = '[mermaid library not loaded]';
    return;
  }
  const id = 'mermaid-' + (++mermaidSeq);
  try {
    mermaid.initialize({ startOnLoad: false, securityLevel: 'loose', theme: theme || 'default' });
    mermaid.render(id, source || '').then(({ svg }) => {
      host.innerHTML = svg;
      const sv = host.querySelector('svg');
      if (sv) {
        sv.style.maxWidth = '100%';
        sv.style.maxHeight = '100%';
        sv.style.width = '100%';
        sv.style.height = '100%';
      }
    }).catch(err => {
      host.textContent = 'Mermaid error: ' + (err && err.message || err);
      host.style.color = '#c00';
      host.style.whiteSpace = 'pre-wrap';
    });
  } catch (err) {
    host.textContent = 'Mermaid error: ' + (err && err.message || err);
  }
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
  renderMermaidInto(host, c.source, c.theme);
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
  box.style.fontFamily = c.fontFamily || 'ui-monospace, SFMono-Regular, Menlo, monospace';
  box.style.fontSize = c.fontSize || '20px';
  box.style.overflow = 'auto';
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

  const runH = c.runButtonH || 'right';
  const btn = document.createElement('div');
  btn.textContent = '▶ Run';
  let posCss = '';
  if (runH === 'left')        posCss = 'left:8px;';
  else if (runH === 'center') posCss = 'left:50%;transform:translateX(-50%);';
  else                        posCss = 'right:8px;';
  btn.style.cssText = 'position:absolute;top:8px;z-index:2;pointer-events:none;' + posCss +
    'background:#2a4a2a;border:1px solid #3a6a3a;color:#fff;padding:4px 10px;border-radius:3px;opacity:.85;';
  if (c.runFontFamily) btn.style.fontFamily = c.runFontFamily;
  if (c.runFontSize)   btn.style.fontSize   = c.runFontSize;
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
  inner.href = c.url || '#';
  inner.target = '_blank';
  inner.onclick = e => {
    // Only open the link if we hold Ctrl/Cmd to avoid accidental navigation while editing
    if (!e.ctrlKey && !e.metaKey) {
      e.preventDefault();
    }
  };

  if (c.fontSize) inner.style.fontSize = c.fontSize;
  if (c.color) inner.style.color = c.color;
  if (c.fontFamily) inner.style.fontFamily = c.fontFamily;
  if (c.bold) inner.style.fontWeight = '700';
  if (c.italic) inner.style.fontStyle = 'italic';
  inner.innerHTML = inlineMd(c.text || 'Link');
  node.appendChild(inner);
}

// Tiny inline-markdown subset matching server.
function inlineMd(s) {
  const lines = String(s).split('\n');
  let htmlOut = '';

  let inUl = false, inOl = false, inTable = false, inBlockquote = false;

  const closeBlocks = () => {
    if (inUl) { htmlOut += '</ul>'; inUl = false; }
    if (inOl) { htmlOut += '</ol>'; inOl = false; }
    if (inTable) { htmlOut += '</tbody></table>'; inTable = false; }
    if (inBlockquote) { htmlOut += '</blockquote>'; inBlockquote = false; }
  };

  const reHR = /^(\-{3,}|\*{3,}|_{3,})\s*$/;
  const reHeading = /^(#{1,6})\s+(.*)$/;
  const reBlockquote = /^>\s?(.*)$/;
  const reTaskUl = /^(\s*)([-*+])\s+\[([ xX])\]\s+(.*)$/;
  const reUl = /^(\s*)([-*+])\s+(.*)$/;
  const reOl = /^(\s*)\d+\.\s+(.*)$/;
  const reTableSep = /^\|?(?:\s*:?-+:?\s*\|)+\s*:?-+:?\s*\|?$/;

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];

    if (reHR.test(line)) {
      closeBlocks(); htmlOut += '<hr style="margin: 8px 0;" />'; continue;
    }

    let m = line.match(reHeading);
    if (m) {
      closeBlocks();
      const level = m[1].length;
      htmlOut += `<h${level} style="margin:0;">${renderInlineJS(m[2])}</h${level}>`;
      continue;
    }

    m = line.match(reBlockquote);
    if (m) {
      if (!inBlockquote) { closeBlocks(); htmlOut += '<blockquote style="margin:0; padding-left:12px; border-left:4px solid #ccc;">'; inBlockquote = true; }
      htmlOut += renderInlineJS(m[1]) + '<br>';
      continue;
    }

    if (line.includes('|')) {
      if (i + 1 < lines.length && reTableSep.test(lines[i+1])) {
        closeBlocks();
        htmlOut += '<table style="border-collapse:collapse; margin:0;"><thead><tr>';
        const cols = line.replace(/(^\||\|$)/g, '').split('|');
        for (const col of cols) {
          htmlOut += `<th style="border:1px solid #ccc; padding:4px 8px;">${renderInlineJS(col.trim())}</th>`;
        }
        htmlOut += '</tr></thead><tbody>';
        inTable = true;
        i++;
        continue;
      } else if (inTable) {
        htmlOut += '<tr>';
        const cols = line.replace(/(^\||\|$)/g, '').split('|');
        for (const col of cols) {
          htmlOut += `<td style="border:1px solid #ccc; padding:4px 8px;">${renderInlineJS(col.trim())}</td>`;
        }
        htmlOut += '</tr>';
        continue;
      }
    }

    m = line.match(reTaskUl);
    if (m) {
      if (!inUl) { closeBlocks(); htmlOut += '<ul style="margin:0; padding:0;">'; inUl = true; }
      const spaces = m[1].length;
      let padStr = '24px';
      if (spaces >= 4) { padStr = '72px'; }
      else if (spaces >= 2) { padStr = '48px'; }
      const checked = (m[3].toLowerCase() === 'x') ? ' checked="checked"' : '';
      htmlOut += `<li style="margin-left:${padStr}; list-style-type:none;"><input type="checkbox" disabled${checked}> ${renderInlineJS(m[4])}</li>`;
      continue;
    }

    m = line.match(reUl);
    if (m) {
      if (!inUl) { closeBlocks(); htmlOut += '<ul style="margin:0; padding:0;">'; inUl = true; }
      const spaces = m[1].length;
      let padStr = '24px';
      let style = 'disc';
      if (spaces >= 4) { padStr = '72px'; style = 'square'; }
      else if (spaces >= 2) { padStr = '48px'; style = 'circle'; }
      htmlOut += `<li style="margin-left:${padStr}; list-style-type:${style}; list-style-position:inside;">${renderInlineJS(m[3])}</li>`;
      continue;
    }

    m = line.match(reOl);
    if (m) {
      if (!inOl) { closeBlocks(); htmlOut += '<ol style="margin:0; padding:0;">'; inOl = true; }
      const spaces = m[1].length;
      let padStr = '24px';
      let style = 'decimal';
      if (spaces >= 4) { padStr = '72px'; style = 'lower-roman'; }
      else if (spaces >= 2) { padStr = '48px'; style = 'lower-alpha'; }
      htmlOut += `<li style="margin-left:${padStr}; list-style-type:${style}; list-style-position:inside;">${renderInlineJS(m[2])}</li>`;
      continue;
    }

    closeBlocks();
    if (line.trim() === '') {
      if (i < lines.length - 1) {
        htmlOut += '<br>';
      }
    } else {
      htmlOut += renderInlineJS(line);
      if (i < lines.length - 1) {
        htmlOut += '<br>';
      }
    }
  }
  closeBlocks();
  return htmlOut;
}

function renderInlineJS(s) {
  let counter = 0;
  const escapedTokens = {};
  s = s.replace(/\\([\\`*_{}\[\]()#+\-.!|~])/g, (_, p1) => {
    counter++;
    const key = `@@ESC${counter}@@`;
    escapedTokens[key] = p1;
    return key;
  });

  s = String(s).replace(/[&<>"]/g, c => ({ '&': '&', '<': '<', '>': '>', '"': '"' }[c]));

  s = s.replace(/`(.*?)`/g, '<code>$1</code>');
  s = s.replace(/!\[(.*?)\]\((.*?)\)/g, '<img alt="$1" src="$2" />');
  s = s.replace(/\[(.*?)\]\((.*?)\)/g, '<a href="$2" target="_blank">$1</a>');
  s = s.replace(/<(https?:\/\/.*?)>/g, '<a href="$1" target="_blank">$1</a>');

  s = s.replace(/\*\*\*(.*?)\*\*\*/g, '<strong><em>$1</em></strong>');
  s = s.replace(/___(.*?)___/g, '<strong><em>$1</em></strong>');
  s = s.replace(/\*\*(.*?)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/__(.*?)__/g, '<strong>$1</strong>');
  s = s.replace(/\*(.*?)\*/g, '<em>$1</em>');
  s = s.replace(/_(.*?)_/g, '<em>$1</em>');
  s = s.replace(/~~(.*?)~~/g, '<del>$1</del>');

  for (const [k, v] of Object.entries(escapedTokens)) {
    const escK = String(k).replace(/[&<>"]/g, c => ({ '&': '&', '<': '<', '>': '>', '"': '"' }[c]));
    const escV = String(v).replace(/[&<>"]/g, c => ({ '&': '&', '<': '<', '>': '>', '"': '"' }[c]));
    s = s.split(escK).join(escV);
    s = s.split(k).join(escV);
  }
  return s;
}

// ---------- Snap guides ----------

// Compute snap targets along each axis: canvas edges/center, and other elements'
// edges/centers. Returns nearest snap (within SNAP_DIST) for x and y separately,
// plus guide lines to draw.
function snapPosition(el, nx, ny) {
  const sl = state.currentSlide;
  const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
  const w = el.size.w, h = el.size.h;

  // candidate snap lines, in canvas-pixel coords
  const xLines = [0, cw / 2, cw];
  const yLines = [0, ch / 2, ch];
  for (const o of sl.elements) {
    if (o.id === el.id) continue;
    if (o.transform && (o.transform.rotate || 0) !== 0) continue; // skip rotated for sanity
    xLines.push(o.position.x, o.position.x + o.size.w / 2, o.position.x + o.size.w);
    yLines.push(o.position.y, o.position.y + o.size.h / 2, o.position.y + o.size.h);
  }

  // For each candidate target line, see which side of `el` snaps to it.
  const candidatesX = [
    { side: 'l', val: nx },
    { side: 'c', val: nx + w / 2 },
    { side: 'r', val: nx + w },
  ];
  const candidatesY = [
    { side: 't', val: ny },
    { side: 'm', val: ny + h / 2 },
    { side: 'b', val: ny + h },
  ];

  let bestX = null, bestDx = SNAP_DIST + 1;
  for (const c of candidatesX) {
    for (const ln of xLines) {
      const d = Math.abs(c.val - ln);
      if (d < bestDx) { bestDx = d; bestX = { c, ln }; }
    }
  }
  let bestY = null, bestDy = SNAP_DIST + 1;
  for (const c of candidatesY) {
    for (const ln of yLines) {
      const d = Math.abs(c.val - ln);
      if (d < bestDy) { bestDy = d; bestY = { c, ln }; }
    }
  }

  const guides = [];
  if (bestX && bestDx <= SNAP_DIST) {
    const shift = bestX.ln - bestX.c.val;
    nx += shift;
    guides.push({ axis: 'x', at: bestX.ln });
  }
  if (bestY && bestDy <= SNAP_DIST) {
    const shift = bestY.ln - bestY.c.val;
    ny += shift;
    guides.push({ axis: 'y', at: bestY.ln });
  }
  return { x: Math.round(nx), y: Math.round(ny), guides };
}

function drawGuides(guides) {
  const layer = document.getElementById('guide-layer');
  if (!layer) return;
  layer.innerHTML = '';
  const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
  for (const g of guides) {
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

// ---------- Selection / drag / resize / rotate ----------

function buildHandles(el) {
  const wrap = document.createElement('div');
  wrap.style.position = 'absolute';
  wrap.style.left = el.position.x + 'px';
  wrap.style.top = el.position.y + 'px';
  wrap.style.width = el.size.w + 'px';
  wrap.style.height = el.size.h + 'px';
  wrap.style.pointerEvents = 'none';
  wrap.style.zIndex = 9998;
  const sx = el.transform.scale.x || 1;
  const sy = el.transform.scale.y || 1;
  wrap.style.transform = `rotate(${el.transform.rotate || 0}deg) scale(${sx},${sy})`;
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
    const inside = state.currentSlide.elements.filter(el =>
      el.position.x < x + w && el.position.x + el.size.w > x &&
      el.position.y < y + h && el.position.y + el.size.h > y
    );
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
  if (!id) { state.selectedIDs = new Set(); return; }
  const ids = (opts && opts.skipGroup) ? [id] : groupPeers(id);
  state.selectedIDs = new Set(ids);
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
}

function onElementMouseDown(ev, el) {
  if (ev.target.closest('.handle')) return;
  if (ev.target.classList.contains('editing-text')) return;
  ev.stopPropagation();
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
  pushHistory();
  const startX = ev.clientX, startY = ev.clientY;
  // Snapshot original positions of every selected element so they move together.
  const sl = state.currentSlide;
  const group = sl.elements.filter(x => state.selectedIDs.has(x.id));
  const originals = group.map(g => ({ id: g.id, x: g.position.x, y: g.position.y }));
  let moved = false;
  function move(e) {
    moved = true;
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
      g.position.x = o.x + shiftX;
      g.position.y = o.y + shiftY;
    }
    renderCanvas(true);
    drawGuides(guidesToDraw);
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
  ev.stopPropagation();
  pushHistory();
  const startX = ev.clientX, startY = ev.clientY;
  const ow = el.size.w, oh = el.size.h;
  // Element rotates around its center, so the center in canvas frame stays put
  // unless we explicitly move it. We keep the OPPOSITE edge anchored:
  // the center moves halfway by the size delta, in the local frame, then
  // back-rotated to the canvas frame.
  const ocx = el.position.x + ow / 2;
  const ocy = el.position.y + oh / 2;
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

    if (e.shiftKey && (dir === 'tl' || dir === 'tr' || dir === 'bl' || dir === 'br')) {
      const ratio = ow / oh;
      // pick the dominant axis
      if (Math.abs(local.x / ow) > Math.abs(local.y / oh)) nh = nw / ratio;
      else nw = nh * ratio;
      // recompute center shift in dominant directions
      if (dir.includes('r')) centerShiftLocalX =  (nw - ow) / 2;
      if (dir.includes('l')) centerShiftLocalX = -(nw - ow) / 2;
      if (dir.includes('b')) centerShiftLocalY =  (nh - oh) / 2;
      if (dir.includes('t')) centerShiftLocalY = -(nh - oh) / 2;
    }

    const world = toWorld(centerShiftLocalX, centerShiftLocalY, deg);
    const ncx = ocx + world.x;
    const ncy = ocy + world.y;
    el.size.w = Math.round(nw);
    el.size.h = Math.round(nh);
    el.position.x = Math.round(ncx - el.size.w / 2);
    el.position.y = Math.round(ncy - el.size.h / 2);
    renderCanvas(true);
    renderInspector();
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    commitDirty();
  }
  document.addEventListener('mousemove', move);
  document.addEventListener('mouseup', up);
}

function startRotate(ev, el) {
  ev.stopPropagation();
  pushHistory();
  const scaler = $('canvas-scaler');
  const r = scaler.getBoundingClientRect();
  const cx = r.left + (el.position.x + el.size.w / 2) * state.scale;
  const cy = r.top  + (el.position.y + el.size.h / 2) * state.scale;
  const startA = Math.atan2(ev.clientY - cy, ev.clientX - cx);
  const orig = el.transform.rotate || 0;
  function move(e) {
    const a = Math.atan2(e.clientY - cy, e.clientX - cx);
    let deg = orig + (a - startA) * 180 / Math.PI;
    if (e.shiftKey) deg = Math.round(deg / 15) * 15;
    el.transform.rotate = Math.round(deg);
    renderCanvas(true);
    renderInspector();
  }
  function up() {
    document.removeEventListener('mousemove', move);
    document.removeEventListener('mouseup', up);
    commitDirty();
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

// ---------- Inspector ----------

function renderInspector() {
  const ins = $('inspector');
  if (!state.currentSlide) {
    ins.innerHTML = '<div class="empty-msg">No slide selected.</div>';
    return;
  }
  const sl = state.currentSlide;
  const sel = sl.elements.find(e => e.id === state.selectedElID);
  if (sel) {
    const multi = state.selectedIDs.size > 1
      ? `<div class="multi-banner">${state.selectedIDs.size} selected — inspector shows the primary; align/distribute applies to all.</div>`
      : '';
    ins.innerHTML = multi + elementInspectorHTML(sel);
    wireElementInspector(sel);
  } else {
    ins.innerHTML = slideInspectorHTML(sl);
    wireSlideInspector(sl);
  }
}

function slideInspectorHTML(sl) {
  const d = state.deck;
  return `
    <h3>Slide</h3>
    <div class="row"><div style="flex:1">
      <label>Title</label>
      <input type="text" id="i-title" value="${escAttr(sl.title || '')}">
    </div></div>
    <div class="row"><div style="flex:1">
      <label>Background color</label>
      ${colorPickerHTML('i-bg', sl.background?.color || '#ffffff')}
    </div></div>
    <div class="row"><div style="flex:1">
      <label>Background image (asset path or URL)</label>
      <div class="inline-pick">
        <input type="text" id="i-bgimg" value="${escAttr(sl.background?.image || '')}">
        <button id="i-bg-browse" type="button" title="Pick from assets/">Browse…</button>
      </div>
    </div></div>
    <div class="row"><div style="flex:1">
      <label>Notes</label>
      <textarea id="i-notes">${escHTML(sl.notes || '')}</textarea>
    </div></div>
    <h3 style="margin-top:16px">Transition (on enter)</h3>
    <div class="row"><div style="flex:1">
      <label>Type</label>
      <select id="i-tr-type">
        <option value="" ${!sl.transition?.type || sl.transition.type === 'none' ? 'selected' : ''}>None</option>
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
    <h3 style="margin-top:16px">Elements (${sl.elements.length})</h3>
    <div class="empty-msg">Click an element to edit it. Use + Element on the canvas toolbar to add.</div>

    <h3 style="margin-top:16px">Deck</h3>
    <div class="row"><div style="flex:1">
      <label>Author</label>
      <input type="text" id="d-author" value="${escAttr(d.author || '')}">
    </div></div>
    <div class="grid-2">
      <div><label>Theme bg</label>${colorPickerHTML('d-theme-bg', d.theme?.background || '#ffffff')}</div>
      <div><label>Theme color</label>${colorPickerHTML('d-theme-col', d.theme?.color || '#222222')}</div>
    </div>
    <div class="row" style="margin-top:6px"><div style="flex:1">
      <label>Theme font family</label>
      ${fontFamilyPickerHTML('d-theme-ff', d.theme?.fontFamily)}
    </div></div>
    <div class="row" style="margin-top:6px"><div style="flex:1">
      <label>Code Theme (Syntax)</label>
      <select id="d-theme-code">
        <option value="prism-tomorrow" ${d.theme?.codeTheme === 'prism-tomorrow' ? 'selected' : ''}>Tomorrow (Dark)</option>
        <option value="prism-okaidia" ${d.theme?.codeTheme === 'prism-okaidia' ? 'selected' : ''}>Okaidia (Dark)</option>
        <option value="prism-twilight" ${d.theme?.codeTheme === 'prism-twilight' ? 'selected' : ''}>Twilight (Dark)</option>
        <option value="prism-dark" ${d.theme?.codeTheme === 'prism-dark' ? 'selected' : ''}>Dark</option>
        <option value="prism" ${d.theme?.codeTheme === 'prism' || !d.theme?.codeTheme ? 'selected' : ''}>Default (Light)</option>
        <option value="prism-solarizedlight" ${d.theme?.codeTheme === 'prism-solarizedlight' ? 'selected' : ''}>Solarized Light</option>
        <option value="prism-coy" ${d.theme?.codeTheme === 'prism-coy' ? 'selected' : ''}>Coy (Light)</option>
      </select>
    </div></div>
    <div class="row" style="margin-top:6px"><div style="flex:1">
      <label>Canvas Format</label>
      <select id="d-canvas-size">
        <option value="1920x1080" ${d.canvas?.width === 1920 && d.canvas?.height === 1080 ? 'selected' : ''}>FHD / 16:9 (1920×1080)</option>
        <option value="1920x1200" ${d.canvas?.width === 1920 && d.canvas?.height === 1200 ? 'selected' : ''}>16:10 (1920×1200)</option>
        <option value="2100x2970" ${d.canvas?.width === 2100 && d.canvas?.height === 2970 ? 'selected' : ''}>A4 Portrait (2100×2970)</option>
        <option value="2970x2100" ${d.canvas?.width === 2970 && d.canvas?.height === 2100 ? 'selected' : ''}>A4 Landscape (2970×2100)</option>
      </select>
    </div></div>
    <div class="row" style="margin-top:6px"><div style="flex:1">
      <label><input type="checkbox" id="d-show-num" ${d.showSlideNumbers ? 'checked' : ''}> Show slide numbers</label>
    </div></div>
  `;
}

function wireSlideInspector(sl) {
  $('i-title').oninput = () => { sl.title = $('i-title').value; markDirty(); };
  wireColorPicker('i-bg', val => {
    sl.background = sl.background || {};
    sl.background.color = val;
    markDirty(); renderCanvas();
  });
  $('i-bgimg').oninput = () => {
    sl.background = sl.background || {};
    sl.background.image = $('i-bgimg').value;
    markDirty(); renderCanvas();
  };
  $('i-bg-browse').onclick = async () => {
    const picked = await openAssetPicker({ mode: 'pick', accept: 'image' });
    if (picked) {
      sl.background = sl.background || {};
      sl.background.image = picked;
      $('i-bgimg').value = picked;
      commitDirty(); renderCanvas();
    }
  };
  $('i-notes').oninput = () => { sl.notes = $('i-notes').value; markDirty(); };

  $('i-tr-type').onchange = () => {
    const type = $('i-tr-type').value;
    if (!type) {
      delete sl.transition;
    } else {
      sl.transition = sl.transition || {};
      sl.transition.type = type;
      if (!sl.transition.duration) sl.transition.duration = 400;
      if (!sl.transition.easing)   sl.transition.easing   = 'ease';
    }
    $('i-tr-extra').style.display = type ? 'block' : 'none';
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

  const d = state.deck;
  $('d-author').oninput = () => { d.author = $('d-author').value; markDirty(); };
  wireColorPicker('d-theme-bg', val => {
    d.theme = d.theme || {}; d.theme.background = val; markDirty();
  });
  wireColorPicker('d-theme-col', val => {
    d.theme = d.theme || {}; d.theme.color = val; markDirty();
  });
  wireFontFamilyPicker('d-theme-ff', val => {
    d.theme = d.theme || {}; d.theme.fontFamily = val; markDirty(); renderCanvas();
  });
  $('d-theme-code').onchange = () => {
    d.theme = d.theme || {}; d.theme.codeTheme = $('d-theme-code').value;
    const themeLink = document.getElementById('prism-theme-link');
    if (themeLink) {
      themeLink.href = '/static/prism/' + d.theme.codeTheme + '.min.css';
    }
    markDirty(); renderCanvas();
  };
  $('d-canvas-size').onchange = () => {
    const parts = $('d-canvas-size').value.split('x');
    d.canvas = { width: parseInt(parts[0], 10), height: parseInt(parts[1], 10) };
    fitCanvas();
    renderCanvas();
    markDirty();
  };
  $('d-show-num').onchange = () => { d.showSlideNumbers = $('d-show-num').checked; markDirty(); };
}

function elementInspectorHTML(el) {
  const t = el.transform || {};
  const al = el.align || {};
  return `
    <h3>${cap(el.type)} element</h3>
    <div class="grid-2">
      <div><label>X</label><input type="number" id="i-x" value="${el.position.x}"></div>
      <div><label>Y</label><input type="number" id="i-y" value="${el.position.y}"></div>
      <div><label>W</label><input type="number" id="i-w" value="${el.size.w}"></div>
      <div><label>H</label><input type="number" id="i-h" value="${el.size.h}"></div>
    </div>
    <div style="margin-top:6px">
      <label>Opacity (${Math.round((el.opacity !== undefined && el.opacity !== null ? el.opacity : 1) * 100)}%)</label>
      <input type="range" id="i-op" min="0" max="1" step="0.05" value="${el.opacity !== undefined && el.opacity !== null ? el.opacity : 1}" style="width:100%">
    </div>
    <h3 style="margin-top:12px">Transform</h3>
    <div class="grid-3">
      <div><label>Scale X</label><input type="number" step="0.1" id="i-sx" value="${t.scale?.x || 1}"></div>
      <div><label>Scale Y</label><input type="number" step="0.1" id="i-sy" value="${t.scale?.y || 1}"></div>
      <div><label>Rotate°</label><input type="number" id="i-rot" value="${t.rotate || 0}"></div>
      <div><label>Skew X°</label><input type="number" id="i-skx" value="${t.skew?.x || 0}"></div>
      <div><label>Skew Y°</label><input type="number" id="i-sky" value="${t.skew?.y || 0}"></div>
      <div><label>Z</label><input type="number" id="i-z" value="${el.z || 0}"></div>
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
    </div>
    <h3 style="margin-top:12px">Content</h3>
    ${contentEditorHTML(el)}
    <h3 style="margin-top:12px">Order</h3>
    <div class="btn-group">
      <button id="i-front" title="Bring to Front">Front</button>
      <button id="i-fwd" title="Bring Forward">Forward</button>
      <button id="i-back" title="Send Backward">Backward</button>
      <button id="i-bottom" title="Send to Back">Back</button>
    </div>
    <div style="margin-top:12px"><button id="i-del" style="width:100%;background:#5a2a2a;border:1px solid #7a3a3a;color:#fff;padding:6px;border-radius:3px;cursor:pointer">Delete element</button></div>
  `;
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
      <textarea id="c-md" style="margin-top:4px;">${escHTML(c.markdown || '')}</textarea>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label><input type="text" id="c-fs" value="${escAttr(c.fontSize || '')}" placeholder="e.g. 64px"></div>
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
    `;
    case 'shape': return `
      <label>Shape</label>
      <div class="btn-group">
        <button id="c-sh-rect" ${(!c.shape || c.shape === 'rect') ? 'class=active' : ''}>Rect</button>
        <button id="c-sh-ellipse" ${c.shape === 'ellipse' ? 'class=active' : ''}>Ellipse</button>
        <button id="c-sh-line" ${c.shape === 'line' ? 'class=active' : ''}>Line</button>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Fill</label>${colorPickerHTML('c-fill', c.fill || '#cccccc')}</div>
        <div><label>Stroke</label>${colorPickerHTML('c-stroke', c.stroke || '#000000')}</div>
        <div><label>Stroke W</label><input type="number" id="c-sw" value="${c.strokeWidth || 0}"></div>
        <div><label>Radius</label><input type="number" id="c-rad" value="${c.radius || 0}"></div>
      </div>
    `;
    case 'code': return `
      <label>Name (referenced by terminal "Use code")</label>
      <input type="text" id="c-name" value="${escAttr(c.name || '')}" placeholder="e.g. main">
      <div class="grid-2" style="margin-top:6px">
        <div><label>Language</label><input type="text" id="c-lang" value="${escAttr(c.language || '')}"></div>
        <div><label>Background</label>${colorPickerHTML('c-bg', c.background || '', 'Default (Theme)', 'code-bg-options')}</div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label><input type="text" id="c-fs" value="${escAttr(c.fontSize || '')}" placeholder="e.g. 16px"></div>
        <div style="grid-column: 1 / -1"><label>Font family</label>${fontFamilyPickerHTML('c-ff', c.fontFamily)}</div>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-edit" ${c.editable ? 'checked' : ''}> Editable in viewer</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-dyn" ${c.dynamic ? 'checked' : ''}> Dynamic source (load from file)</label>
      </div>
      <div id="c-dyn-opts" style="display:${c.dynamic ? 'block' : 'none'}; padding: 8px; background: #333; margin-top:4px; border-radius: 4px;">
        <label>File path</label>
        <div class="inline-pick">
          <input type="text" id="c-file" value="${escAttr(c.file || '')}" placeholder="e.g. main.go">
          <button id="c-file-browse" type="button" title="Pick file">Browse…</button>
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
    case 'mermaid': return `
      <label>Mermaid source</label>
      <textarea id="c-src" style="min-height:200px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escHTML(c.source || '')}</textarea>
      <div class="grid-2" style="margin-top:6px">
        <div>
          <label>Theme</label>
          <select id="c-theme">
            <option value="default" ${(!c.theme || c.theme === 'default') ? 'selected' : ''}>default</option>
            <option value="dark" ${c.theme === 'dark' ? 'selected' : ''}>dark</option>
            <option value="forest" ${c.theme === 'forest' ? 'selected' : ''}>forest</option>
            <option value="neutral" ${c.theme === 'neutral' ? 'selected' : ''}>neutral</option>
            <option value="base" ${c.theme === 'base' ? 'selected' : ''}>base</option>
          </select>
        </div>
        <div><label>Background</label>${colorPickerHTML('c-bg', c.background || '', 'e.g. #ffffff or transparent')}</div>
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
        <div><label>Font size</label><input type="text" id="c-fs" value="${escAttr(c.fontSize || '')}" placeholder="e.g. 64px"></div>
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
    case 'terminal': return `
      <label>Command (runs via <code>sh -c</code> on the server)</label>
      <textarea id="c-cmd" style="min-height:80px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace">${escHTML(c.command || '')}</textarea>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Working dir (relative to deck)</label><input type="text" id="c-cwd" value="${escAttr(c.cwd || '')}" placeholder="."></div>
        <div><label>Prompt</label><input type="text" id="c-prompt" value="${escAttr(c.prompt || '$ ')}"></div>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-auto" ${c.autoRun ? 'checked' : ''}> Auto-run on viewer</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-hide" ${c.hideCommand ? 'checked' : ''}> Hide command (show output only)</label>
      </div>
      <div style="margin-top:6px">
        <label><input type="checkbox" id="c-show-exit" ${c.showExitCode ? 'checked' : ''}> Show exit code</label>
      </div>
      <label style="margin-top:6px">Run button position</label>
      <div class="btn-group" id="c-runh-grp">
        <button data-v="left"   ${c.runButtonH === 'left' ? 'class=active' : ''}>Left</button>
        <button data-v="center" ${c.runButtonH === 'center' ? 'class=active' : ''}>Center</button>
        <button data-v="right"  ${(!c.runButtonH || c.runButtonH === 'right') ? 'class=active' : ''}>Right</button>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Run font size</label><input type="text" id="c-runfs" value="${escAttr(c.runFontSize || '')}" placeholder="14px"></div>
        <div><label>Run font family</label>${fontFamilyPickerHTML('c-runff', c.runFontFamily)}</div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Font size</label><input type="text" id="c-fs" value="${escAttr(c.fontSize || '')}" placeholder="20px"></div>
        <div><label>Font family</label>${fontFamilyPickerHTML('c-ff', c.fontFamily)}</div>
      </div>
      <div class="grid-2" style="margin-top:6px">
        <div><label>Background</label>${colorPickerHTML('c-bg', c.background || '', '#1e1e1e')}</div>
        <div><label>Text color</label>${colorPickerHTML('c-col', c.color || '', '#f0f0f0')}</div>
      </div>
      <h3 style="margin-top:12px">Code splice (optional)</h3>
      <label>Use code element by name (writes its current source to a file before running, restores after)</label>
      <input type="text" id="c-usecode" value="${escAttr(c.useCode || '')}" placeholder="e.g. main">
      <label style="margin-top:6px">Target file (overrides; falls back to code's <code>file</code> when dynamic)</label>
      <input type="text" id="c-tgtfile" value="${escAttr(c.targetFile || '')}" placeholder="e.g. main.go">
      <div style="margin-top:8px"><button id="c-run" style="width:100%;background:#2a4a2a;border:1px solid #3a6a3a;color:#fff;padding:6px;border-radius:3px;cursor:pointer">▶ Test run</button></div>
      <pre id="c-run-out" style="margin-top:6px;max-height:200px;overflow:auto;background:#111;color:#ddd;padding:8px;border-radius:3px;font-size:12px;display:none;white-space:pre-wrap;"></pre>
    `;
    default: return '<div class="empty-msg">Unknown type.</div>';
  }
}

function wireElementInspector(el) {
  const num = (id, set) => { const n = $(id); if (n) n.oninput = () => { set(parseFloat(n.value) || 0); markDirty(); renderCanvas(); }; };
  num('i-x',  v => el.position.x = v);
  num('i-y',  v => el.position.y = v);
  num('i-w',  v => el.size.w = v);
  num('i-h',  v => el.size.h = v);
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
      renderCanvas();
    };
  }

  $('i-h-grp').querySelectorAll('button').forEach(b => b.onclick = () => {
    el.align.h = b.dataset.v; markDirty(); renderCanvas(); renderInspector();
  });
  $('i-v-grp').querySelectorAll('button').forEach(b => b.onclick = () => {
    el.align.v = b.dataset.v; markDirty(); renderCanvas(); renderInspector();
  });

  $('i-front').onclick = () => changeOrder('front');
  $('i-fwd').onclick = () => changeOrder('fwd');
  $('i-back').onclick = () => changeOrder('backwd');
  $('i-bottom').onclick = () => changeOrder('bottom');
  $('i-del').onclick = () => {
    state.currentSlide.elements = state.currentSlide.elements.filter(x => x.id !== el.id);
    state.selectedIDs.delete(el.id);
    if (state.selectedElID === el.id) state.selectedElID = state.selectedIDs.size ? [...state.selectedIDs][0] : null;
    markDirty(); renderCanvas(); renderInspector();
  };

  // type-specific
  el.content = el.content || {};
  switch (el.type) {
    case 'text':
      $('c-md').oninput = () => { el.content.markdown = $('c-md').value; markDirty(); renderCanvas(); };
      $('c-plain').onchange = () => { el.content.isPlaintext = $('c-plain').checked; markDirty(); renderCanvas(); };
      $('c-fs').oninput = () => { el.content.fontSize = $('c-fs').value; markDirty(); renderCanvas(); };
      wireColorPicker('c-col', val => { el.content.color = val; markDirty(); renderCanvas(); });
      wireFontFamilyPicker('c-ff', val => { el.content.fontFamily = val; markDirty(); renderCanvas(); });
      $('c-b').onclick = () => { el.content.bold = !el.content.bold; markDirty(); renderCanvas(); renderInspector(); };
      $('c-i').onclick = () => { el.content.italic = !el.content.italic; markDirty(); renderCanvas(); renderInspector(); };
      break;
    case 'image':
      $('c-src').oninput = () => { el.content.src = $('c-src').value; markDirty(); renderCanvas(); };
      $('c-browse').onclick = async () => {
        const picked = await openAssetPicker({ mode: 'pick', accept: 'image' });
        if (picked) {
          el.content.src = picked;
          $('c-src').value = picked;
          commitDirty(); renderCanvas();
        }
      };
      $('c-upload').onchange = async () => {
        const f = $('c-upload').files[0];
        if (!f) return;
        const path = await uploadFile(f);
        if (path) {
          el.content.src = '/' + path;
          $('c-src').value = el.content.src;
          commitDirty(); renderCanvas();
        }
      };
      $('c-fit-contain').onclick = () => { el.content.fit = 'contain'; markDirty(); renderCanvas(); renderInspector(); };
      $('c-fit-cover').onclick = () => { el.content.fit = 'cover'; markDirty(); renderCanvas(); renderInspector(); };
      break;
    case 'shape':
      $('c-sh-rect').onclick = () => { el.content.shape = 'rect'; markDirty(); renderCanvas(); renderInspector(); };
      $('c-sh-ellipse').onclick = () => { el.content.shape = 'ellipse'; markDirty(); renderCanvas(); renderInspector(); };
      $('c-sh-line').onclick = () => { el.content.shape = 'line'; markDirty(); renderCanvas(); renderInspector(); };
      wireColorPicker('c-fill', val => { el.content.fill = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-stroke', val => { el.content.stroke = val; markDirty(); renderCanvas(); });
      $('c-sw').oninput = () => { el.content.strokeWidth = parseInt($('c-sw').value, 10) || 0; markDirty(); renderCanvas(); };
      $('c-rad').oninput = () => { el.content.radius = parseInt($('c-rad').value, 10) || 0; markDirty(); renderCanvas(); };
      break;
    case 'code':
      $('c-name').oninput = () => { el.content.name = $('c-name').value; markDirty(); };
      $('c-lang').oninput = () => { el.content.language = $('c-lang').value; markDirty(); renderCanvas(); };
      wireColorPicker('c-bg', val => { el.content.background = val; markDirty(); renderCanvas(); });
      $('c-fs').oninput = () => { el.content.fontSize = $('c-fs').value; markDirty(); renderCanvas(); };
      wireFontFamilyPicker('c-ff', val => { el.content.fontFamily = val; markDirty(); renderCanvas(); });
      $('c-edit').onchange = () => { el.content.editable = $('c-edit').checked; markDirty(); renderCanvas(); };
      $('c-src').oninput = () => { el.content.source = $('c-src').value; markDirty(); renderCanvas(); };
      $('c-dyn').onchange = () => {
        el.content.dynamic = $('c-dyn').checked;
        $('c-dyn-opts').style.display = el.content.dynamic ? 'block' : 'none';
        $('c-src-opt').style.display = el.content.dynamic ? 'none' : 'block';
        markDirty(); renderCanvas();
      };
      $('c-file').oninput = () => { el.content.file = $('c-file').value; markDirty(); renderCanvas(); };
      $('c-file-browse').onclick = async () => {
        const picked = await openAssetPicker({ mode: 'pick' });
        if (picked) {
          el.content.file = picked.replace(/^\//, ''); // Remove leading slash if any
          $('c-file').value = el.content.file;
          commitDirty(); renderCanvas();
        }
      };
      $('c-start').oninput = () => { el.content.startLine = parseInt($('c-start').value, 10) || 1; markDirty(); renderCanvas(); };
      $('c-lines').oninput = () => { el.content.lines = parseInt($('c-lines').value, 10) || 0; markDirty(); renderCanvas(); };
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
      $('c-html').oninput = () => { el.content.html = $('c-html').value; markDirty(); renderCanvas(); };
      break;
    case 'mermaid':
      $('c-src').oninput = () => { el.content.source = $('c-src').value; markDirty(); renderCanvas(); };
      $('c-theme').onchange = () => { el.content.theme = $('c-theme').value; markDirty(); renderCanvas(); };
      wireColorPicker('c-bg', val => { el.content.background = val; markDirty(); renderCanvas(); });
      break;
    case 'url':
      $('c-url').oninput = () => { el.content.url = $('c-url').value; markDirty(); renderCanvas(); };
      $('c-text').oninput = () => { el.content.text = $('c-text').value; markDirty(); renderCanvas(); };
      $('c-fs').oninput = () => { el.content.fontSize = $('c-fs').value; markDirty(); renderCanvas(); };
      wireColorPicker('c-col', val => { el.content.color = val; markDirty(); renderCanvas(); });
      wireFontFamilyPicker('c-ff', val => { el.content.fontFamily = val; markDirty(); renderCanvas(); });
      $('c-b').onclick = () => { el.content.bold = !el.content.bold; markDirty(); renderCanvas(); renderInspector(); };
      $('c-i').onclick = () => { el.content.italic = !el.content.italic; markDirty(); renderCanvas(); renderInspector(); };
      break;
    case 'terminal':
      $('c-cmd').oninput = () => { el.content.command = $('c-cmd').value; markDirty(); renderCanvas(); };
      $('c-cwd').oninput = () => { el.content.cwd = $('c-cwd').value; markDirty(); renderCanvas(); };
      $('c-prompt').oninput = () => { el.content.prompt = $('c-prompt').value; markDirty(); renderCanvas(); };
      $('c-auto').onchange = () => { el.content.autoRun = $('c-auto').checked; markDirty(); };
      $('c-hide').onchange = () => { el.content.hideCommand = $('c-hide').checked; markDirty(); renderCanvas(); };
      $('c-show-exit').onchange = () => { el.content.showExitCode = $('c-show-exit').checked; markDirty(); };
      $('c-runh-grp').querySelectorAll('button').forEach(b => b.onclick = () => {
        el.content.runButtonH = b.dataset.v; markDirty(); renderCanvas(); renderInspector();
      });
      $('c-runfs').oninput = () => { el.content.runFontSize = $('c-runfs').value; markDirty(); renderCanvas(); };
      wireFontFamilyPicker('c-runff', val => { el.content.runFontFamily = val; markDirty(); renderCanvas(); });
      $('c-fs').oninput = () => { el.content.fontSize = $('c-fs').value; markDirty(); renderCanvas(); };
      wireFontFamilyPicker('c-ff', val => { el.content.fontFamily = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-bg', val => { el.content.background = val; markDirty(); renderCanvas(); });
      wireColorPicker('c-col', val => { el.content.color = val; markDirty(); renderCanvas(); });
      $('c-usecode').oninput = () => { el.content.useCode = $('c-usecode').value; markDirty(); renderCanvas(); };
      $('c-tgtfile').oninput = () => { el.content.targetFile = $('c-tgtfile').value; markDirty(); renderCanvas(); };
      $('c-run').onclick = () => {
        const out = $('c-run-out');
        out.style.display = 'block';
        out.textContent = '';
        runTerminalCommand(el.content.command, el.content.cwd, {
          onLine: (line, stream) => {
            const span = document.createElement('div');
            if (stream === 'stderr') span.style.color = '#ff8888';
            span.textContent = line;
            out.appendChild(span);
            out.scrollTop = out.scrollHeight;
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
  }
}

// ---------- Add element ----------

function addElement(type) {
  const sl = state.currentSlide;
  if (!sl) return;
  const id = 'e' + Math.random().toString(36).slice(2, 8);
  const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
  const w = type === 'shape' ? 320 : 800;
  const h = type === 'shape' ? 320 : 200;
  const maxZ = sl.elements.reduce((m, e) => Math.max(m, e.z || 0), 0);
  const el = {
    id,
    type,
    position: { x: Math.round((cw - w) / 2), y: Math.round((ch - h) / 2) },
    size: { w, h },
    transform: { scale: { x: 1, y: 1 }, rotate: 0, skew: { x: 0, y: 0 } },
    align: { h: 'center', v: 'middle' },
    z: maxZ + 1,
    content: defaultContent(type),
  };
  sl.elements.push(el);
  selectOnly(id);
  markDirty();
  renderCanvas();
  renderInspector();
}

function defaultContent(type) {
  switch (type) {
    case 'text':  return { markdown: 'Text', fontSize: '64px', color: '#222' };
    case 'image': return { src: '', fit: 'contain' };
    case 'shape': return { shape: 'rect', fill: '#3366ff', radius: 16 };
    case 'code':  return { language: 'go', source: 'fmt.Println("hello")' };
    case 'embed': return { html: '<h1 style="font-family:sans-serif">Embed</h1>' };
    case 'url':   return { url: 'https://', text: 'Click here', fontSize: '64px', color: '#0066cc' };
    case 'terminal': return {
      command: 'echo hello && date',
      cwd: '',
      autoRun: false,
      runButtonH: 'right',
      prompt: '$ ',
      fontSize: '20px',
      background: '#1e1e1e',
      color: '#f0f0f0',
    };
    case 'mermaid': return {
      source: 'flowchart LR\n  A[Start] --> B{Decide}\n  B -->|Yes| C[OK]\n  B -->|No| D[Stop]',
      theme: 'default',
      background: '',
    };
  }
  return {};
}

// ---------- Save / dirty ----------

function markDirty() {
  state.dirty = true;
  $('dirty').textContent = '● unsaved';
  $('dirty').classList.remove('clean');
  if (state.saveTimer) clearTimeout(state.saveTimer);
  state.saveTimer = setTimeout(saveNow, 1000);
  scheduleHistorySnapshot();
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
  }, 400);
}

async function saveNow() {
  if (state.saveTimer) { clearTimeout(state.saveTimer); state.saveTimer = null; }
  // Capture editor-owned fields locally; the slide order on disk is the
  // authoritative source for `slides` (it changes via slide CRUD endpoints,
  // not via this editor's deck UI), so we never overwrite it here.
  state.deck.title = $('deck-title').value;
  const editorOwned = {
    title: state.deck.title,
    author: state.deck.author || '',
    canvas: state.deck.canvas,
    theme: state.deck.theme || {},
    showSlideNumbers: !!state.deck.showSlideNumbers,
  };

  const deckTask = (async () => {
    const fresh = await api.deck();
    const merged = { ...fresh, ...editorOwned };
    // Keep `slides` from the fresh read.
    merged.slides = fresh.slides || [];
    const written = await api.putDeck(merged);
    state.deck = written;
    state.slideIDs = written.slides || [];
    // Reflect any new slides that landed out-of-band (e.g. another tab,
    // direct API call) without nuking the user's selection.
    if (written.slides && written.slides.length !== document.querySelectorAll('.thumb').length) {
      await refreshThumbs();
    }
  })();

  const tasks = [deckTask];
  if (state.currentSlide) {
    const id = state.currentSlide.id;
    tasks.push(api.putSlide(state.currentSlide).then(async () => {
      state.thumbHTML[id] = await api.render(id);
      state.slideTitles[id] = state.currentSlide.title || '';
      renderRail();
    }));
  }
  await Promise.all(tasks);
  state.dirty = false;
  $('dirty').textContent = '✓ saved';
  $('dirty').classList.add('clean');
}

// ---------- Slide CRUD ----------

async function addSlide() {
  const created = await api.newSlide({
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
  });
  state.deck = await api.deck();
  state.slideIDs = state.deck.slides;
  await refreshThumbs();
  await selectSlide(created.id);
}

async function duplicate(id) {
  const created = await api.duplicate(id);
  state.deck = await api.deck();
  state.slideIDs = state.deck.slides;
  await refreshThumbs();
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
      // Try to use the image's natural size, capped by canvas.
      let w = 800, h = 600;
      try {
        const dims = await imageDimensions('/' + path);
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
        content: { src: '/' + path, fit: 'contain' },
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
  const removed = state.selectedIDs;
  sl.elements = sl.elements.filter(x => !removed.has(x.id));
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
    await selectSlide(state.slideIDs[0]);
  } else {
    renderCanvas();
    renderInspector();
  }
}

// ---------- Layout ----------

function fitCanvas() {
  if (!state.deck) return;
  const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
  const scaler = $('canvas-scaler');
  scaler.style.width = cw + 'px';
  scaler.style.height = ch + 'px';
  const area = $('canvas-area');
  const aw = Math.max(0, area.clientWidth - 32), ah = Math.max(0, area.clientHeight - 32);
  const s = Math.max(0.05, Math.min(aw / cw, ah / ch));
  state.scale = s;
  scaler.style.transform = `scale(${s})`;
  scaler.style.position = 'absolute';
  scaler.style.left = ((area.clientWidth - cw * s) / 2) + 'px';
  scaler.style.top  = ((area.clientHeight - ch * s) / 2) + 'px';
}

// ---------- Keys ----------

function onKeyDown(e) {
  if (e.target.matches('input, textarea, [contenteditable=true]')) return;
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
    pushHistory();
    const sl = state.currentSlide;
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
    return;
  }
  if (state.selectedIDs.size) {
    const sl = state.currentSlide;
    const group = sl.elements.filter(x => state.selectedIDs.has(x.id));
    if (!group.length) return;
    const step = e.shiftKey ? 10 : 1;
    let handled = true;
    switch (e.key) {
      case 'ArrowLeft':  group.forEach(g => g.position.x -= step); break;
      case 'ArrowRight': group.forEach(g => g.position.x += step); break;
      case 'ArrowUp':    group.forEach(g => g.position.y -= step); break;
      case 'ArrowDown':  group.forEach(g => g.position.y += step); break;
      case 'Delete':
      case 'Backspace':
        sl.elements = sl.elements.filter(x => !state.selectedIDs.has(x.id));
        selectOnly(null);
        break;
      case 'Escape':
        selectOnly(null);
        break;
      default: handled = false;
    }
    if (handled) {
      e.preventDefault();
      markDirty();
      renderCanvas();
      renderInspector();
    }
  }
}

// ---------- Toolbar wiring ----------

// Dynamic file monitoring for code elements
setInterval(() => {
  if (!state.currentSlide) return;
  const dynCodes = state.currentSlide.elements.filter(e => e.type === 'code' && e.content?.dynamic && e.content?.file);
  if (!dynCodes.length) return;

  dynCodes.forEach(el => {
    api.file(el.content.file).then(text => {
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
    }).catch(() => {});
  });
}, 2000);

window.addEventListener('DOMContentLoaded', () => {
  $('btn-add').onclick = addSlide;
  $('btn-save').onclick = saveNow;
  $('btn-undo').onclick = undo;
  $('btn-redo').onclick = redo;
  $('btn-theme').onclick = toggleTheme;
  $('btn-assets').onclick = () => openAssetPicker({ mode: 'manage' });
  // Restore theme preference.
  if (localStorage.getItem('slides.theme') === 'light') document.body.classList.add('light');
  $('deck-title').oninput = markDirty;
  wireAssetModal();

  // add-element menu
  const menu = $('add-menu');
  $('btn-add-el').onclick = e => {
    e.stopPropagation();
    menu.classList.toggle('open');
  };
  document.addEventListener('click', () => menu.classList.remove('open'));
  menu.querySelectorAll('[data-add]').forEach(b => {
    b.onclick = () => { addElement(b.dataset.add); menu.classList.remove('open'); };
  });
  $('align-bar').querySelectorAll('button[data-align]').forEach(b => {
    b.onclick = () => alignSelection(b.dataset.align);
  });
  $('btn-group').onclick = groupSelection;
  $('btn-ungroup').onclick = ungroupSelection;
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
    if (assetPicker.selected) closeAssetPicker('/' + assetPicker.selected);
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
      $('asset-pick').disabled = false;
      renderAssetGrid();
    }
  };
  // Drop files onto the modal body.
  const body = $('asset-grid');
  ['dragenter', 'dragover'].forEach(ev => body.addEventListener(ev, e => {
    if (e.dataTransfer?.types?.includes('Files')) {
      e.preventDefault();
      body.classList.add('drag-target');
    }
  }));
  ['dragleave', 'drop'].forEach(ev => body.addEventListener(ev, () => body.classList.remove('drag-target')));
  body.addEventListener('drop', async e => {
    if (!e.dataTransfer?.files?.length) return;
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
function cap(s) { return s ? s[0].toUpperCase() + s.slice(1) : s; }

function fontFamilyPickerHTML(id, val) {
  const isPreset = !val || [
    "-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif",
    "ui-monospace, SFMono-Regular, Menlo, monospace",
    "Georgia, 'Times New Roman', Times, serif",
    "Arial, Helvetica, sans-serif",
    "'Courier New', Courier, monospace",
    "'Comic Sans MS', 'Comic Sans', cursive",
    "Impact, fantasy",
    "'Open Sans', Arial, sans-serif"
  ].includes(val);

  return `
    <select id="${id}-sel" style="width:100%">
      <option value="" ${!val ? 'selected' : ''}>Default</option>
      <option value="-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif" ${val === "-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif" ? 'selected' : ''}>System Sans-serif</option>
      <option value="'Open Sans', Arial, sans-serif" ${val === "'Open Sans', Arial, sans-serif" ? 'selected' : ''}>Open Sans</option>
      <option value="Arial, Helvetica, sans-serif" ${val === "Arial, Helvetica, sans-serif" ? 'selected' : ''}>Arial</option>
      <option value="Georgia, 'Times New Roman', Times, serif" ${val === "Georgia, 'Times New Roman', Times, serif" ? 'selected' : ''}>System Serif</option>
      <option value="ui-monospace, SFMono-Regular, Menlo, monospace" ${val === "ui-monospace, SFMono-Regular, Menlo, monospace" ? 'selected' : ''}>System Monospace</option>
      <option value="'Courier New', Courier, monospace" ${val === "'Courier New', Courier, monospace" ? 'selected' : ''}>Courier New</option>
      <option value="'Comic Sans MS', 'Comic Sans', cursive" ${val === "'Comic Sans MS', 'Comic Sans', cursive" ? 'selected' : ''}>Comic Sans</option>
      <option value="Impact, fantasy" ${val === "Impact, fantasy" ? 'selected' : ''}>Impact</option>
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

function colorPickerHTML(id, value, placeholder = '', listID = '') {
  let hexValue = '#ffffff';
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
