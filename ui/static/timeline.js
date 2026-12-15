// Slide-action timeline: the "Timeline" tab of the editor's bottom pane.
//
// Draws the slide's actions as bars on a time ruler, one row per element:
// "On load" first, then one segment per click. Lines between bars show how
// they chain — a solid elbow for "after previous", a dashed drop for "with
// previous" — so parallel vs sequential is visible at a glance.
//
// The playhead previews the slide at any moment: click or drag on the ruler
// and the canvas shows every element where it would be at that time (an
// approximation — canned effects collapse to opacity; ▶ Play in the toolbar
// stays the full-fidelity preview).
//
// Editing:
//   - drag a bar          retime it; dropping it where it overlaps the batch
//                         makes it "with previous", past the batch end makes
//                         it "after previous" (the start mode follows where
//                         you put it). Drop it on another step to move it.
//   - drag a bar's edge   change its duration
//   - click a bar         select it (and its element); edit it in the strip
//   - Add ▾               add an effect for the selected element at the
//                         playhead (or as a new click step)
//
// Loaded after editor.js and uses its globals (state, markDirty,
// renderCanvas, renderInspector, targetSummary,
// targetableElements, defaultSlideActionFor, convertSlideActionType,
// ACTION_TYPE_OPTIONS, escHTML, escAttr, selectOnly).

(function () {
  'use strict';

  const TL = {
    playhead: null,   // null = editing the start state; else { g, t } (g = group index, -1 = before load)
    sel: null,        // selected action object (identity survives reorders)
    pxPerMs: 0.12,    // zoom: 1 s = 120 px
    playing: null,    // rAF handle while the timeline plays
    renderQueued: false,
  };
  window.timelineState = TL;

  const LABEL_W = 180;
  const START_W = 64;   // "Start" column for starting-state markers
  const GAP = 28;       // space before each step (the click marker sits here)
  const MIN_GROUP_W = 70;
  const TAIL_W = 110;   // "next click" drop zone after the last step
  const ROW_H = 28;
  const SNAP_MS = 50;
  const SNAP_PX = 8;

  const ENTER = new Set(['fade-in', 'fly-in', 'zoom-in', 'wipe']);
  const EXIT = new Set(['fade-out', 'zoom-out']);

  const durOf = a => Math.max(0, a.duration ?? 500);
  const isLeader = a => a.trigger === 'auto' || a.trigger === 'click';
  const isFollower = a => a.trigger === 'after-previous' || a.trigger === 'with-previous';

  // ── Schedule ─────────────────────────────────────────────────────────────
  //
  // Mirrors action-runtime.js: inits are folded away (they never break a
  // chain); auto/click start a chain at t=0 of their step; with-previous joins
  // the current batch (its start + delay); after-previous starts a new batch
  // when the current batch's longest member ends. All auto chains share the
  // "On load" step and run in parallel.

  function computeSchedule(actions) {
    const items = new Array(actions.length);
    const groups = [];
    let load = null, clickN = 0, chain = null;
    const orphans = [];
    for (let i = 0; i < actions.length; i++) {
      const a = actions[i] || {};
      const trig = a.trigger || 'click';
      if (trig === 'init') { items[i] = { i, a, kind: 'init' }; continue; }
      if (trig === 'auto' || trig === 'click') {
        let g;
        if (trig === 'auto') {
          if (!load) { load = { kind: 'load', label: 'On load', items: [], end: 0 }; }
          g = load;
        } else {
          clickN++;
          g = { kind: 'click', n: clickN, label: 'Click ' + clickN, items: [], end: 0, leader: a };
          groups.push(g);
        }
        const start = a.delay || 0;
        chain = { g, batchStart: 0, batchEnd: start + durOf(a), endItem: i, leader: i };
        const it = { i, a, kind: 'step', g, start, end: start + durOf(a), ctxStart: 0, ctxEnd: 0, anchor: null };
        items[i] = it; g.items.push(it);
      } else {
        if (!chain) { const it = { i, a, kind: 'orphan', start: 0, end: durOf(a) }; items[i] = it; orphans.push(it); continue; }
        const g = chain.g;
        const ctxStart = chain.batchStart, ctxEnd = chain.batchEnd;
        let start, anchor;
        if (trig === 'with-previous') {
          start = chain.batchStart + (a.delay || 0);
          anchor = chain.leader;
          if (start + durOf(a) > chain.batchEnd) { chain.batchEnd = start + durOf(a); chain.endItem = i; }
        } else {
          anchor = chain.endItem;
          chain.batchStart = chain.batchEnd;
          start = chain.batchStart + (a.delay || 0);
          chain.batchEnd = start + durOf(a);
          chain.endItem = i;
          chain.leader = i;
        }
        const it = { i, a, kind: 'step', g, start, end: start + durOf(a), ctxStart, ctxEnd, anchor };
        items[i] = it; g.items.push(it);
      }
      items[i].after = { batchStart: chain.batchStart, batchEnd: chain.batchEnd };
    }
    if (load) groups.unshift(load);
    for (const g of groups) g.end = g.items.reduce((m, it) => Math.max(m, it.end), 0);
    return { items, groups, orphans };
  }

  // ── Labels ───────────────────────────────────────────────────────────────

  function typeLabel(key) {
    const o = (typeof ACTION_TYPE_OPTIONS !== 'undefined') && ACTION_TYPE_OPTIONS.find(o => o.value === key);
    return o ? o.label.replace(/ to$/, '').replace(' (pause)', '') : key;
  }

  function actionLabel(a) {
    if (a.type === 'wait') return 'Pause';
    if (a.type === 'move-start') return 'Move to start';
    if (a.to) {
      const parts = [];
      if (a.to.position) parts.push('Move');
      if (a.to.size) parts.push('Resize');
      if (a.to.transform) parts.push(typeof a.to.transform.rotate === 'number' ? `Rotate ${a.to.transform.rotate}°` : 'Transform');
      if (typeof a.to.opacity === 'number') parts.push(`Opacity ${Math.round(a.to.opacity * 100)}%`);
      if (a.to.color) parts.push('Color');
      if (a.to.background) parts.push('Fill');
      return parts.join(' + ') || 'Change';
    }
    const arrows = { left: '←', right: '→', up: '↑', down: '↓' };
    let s = typeLabel(a.type || 'fade-in');
    if ((a.type === 'fly-in' || a.type === 'wipe') && a.direction) s += ' ' + (arrows[a.direction] || '');
    if (a.type === 'spin' && a.loop) s += ' ∞';
    return s;
  }

  function initLabel(a) {
    if (!a.to) return 'start state';
    const p = [];
    if (typeof a.to.opacity === 'number') p.push(a.to.opacity === 0 ? 'hidden' : `opacity ${Math.round(a.to.opacity * 100)}%`);
    if (a.to.position) p.push(`at ${a.to.position.x ?? '·'}, ${a.to.position.y ?? '·'}`);
    if (a.to.size) p.push(`${a.to.size.w ?? '·'}×${a.to.size.h ?? '·'}`);
    if (a.to.transform && typeof a.to.transform.rotate === 'number') p.push(`${a.to.transform.rotate}°`);
    if (a.to.color) p.push('color ' + a.to.color);
    if (a.to.background) p.push('fill ' + a.to.background);
    return 'Starts ' + (p.join(', ') || 'changed');
  }

  function barKind(a) {
    if (a.type === 'wait') return 'wait';
    if (a.to) return 'change';
    if (ENTER.has(a.type)) return 'enter';
    if (EXIT.has(a.type)) return 'exit';
    return 'change';
  }

  const fmtS = ms => {
    const s = ms / 1000;
    return (Math.round(s * 100) / 100) + 's';
  };

  // ── Layout ───────────────────────────────────────────────────────────────

  function layout(S) {
    const sc = TL.pxPerMs;
    let x = START_W;
    for (const g of S.groups) {
      g.x = x + GAP;
      g.w = Math.max(MIN_GROUP_W, g.end * sc + 24);
      x = g.x + g.w;
    }
    const tailX = x + GAP;
    const width = tailX + TAIL_W;
    return { tailX, width };
  }

  // Rows: one per target element in order of first appearance, then "Pause"
  // for waits, then "Not played" orphans fold into their target rows.
  function buildRows(sl, S) {
    const rows = [];
    const byTarget = new Map();
    const els = targetableElements(sl);
    for (const it of S.items) {
      if (!it) continue;
      const a = it.a;
      const key = a.type === 'wait' ? '__wait' : (a.target || '__none');
      if (!byTarget.has(key)) {
        const el = els.find(e => e.id === a.target);
        const label = key === '__wait' ? 'Pause' : el ? targetSummary(el) : `(missing ${a.target || 'target'})`;
        const row = { key, label, el, items: [], idx: 0, missing: key !== '__wait' && !el };
        byTarget.set(key, row);
        rows.push(row);
      }
      byTarget.get(key).items.push(it);
    }
    const wait = byTarget.get('__wait');
    if (wait) { rows.splice(rows.indexOf(wait), 1); rows.push(wait); }
    // A selected element with no animation yet gets an empty row, so you can
    // click into it to give it one.
    for (const id of (state.selectedIDs || [])) {
      if (byTarget.has(id)) continue;
      const el = els.find(e => e.id === id);
      if (!el) continue;
      const row = { key: id, label: targetSummary(el), el, items: [], idx: 0, pending: true };
      byTarget.set(id, row);
      rows.push(row);
    }
    rows.forEach((r, k) => { r.idx = k; for (const it of r.items) it.row = k; });
    return rows;
  }

  // ── Render ───────────────────────────────────────────────────────────────

  function scheduleRender() {
    if (TL.renderQueued) return;
    TL.renderQueued = true;
    requestAnimationFrame(() => { TL.renderQueued = false; render(); });
  }

  function visible() {
    const body = document.getElementById('timeline-body');
    return !!body && body.offsetParent !== null;
  }

  function render() {
    const count = document.getElementById('tl-count');
    const sl = state.currentSlide;
    const actions = (sl && Array.isArray(sl.actions)) ? sl.actions : [];
    if (count) count.textContent = actions.length ? String(actions.length) : '';
    if (!visible()) return;
    const head = document.getElementById('tl-head');
    const scroll = document.getElementById('tl-scroll');
    if (!head || !scroll) return;
    if (!sl) { head.innerHTML = ''; scroll.innerHTML = '<div class="tl-empty">No slide selected.</div>'; return; }
    if (TL.sel && !actions.includes(TL.sel)) TL.sel = null;

    const S = computeSchedule(actions);
    const L = layout(S);
    const rows = buildRows(sl, S);
    TL._S = S; TL._L = L; TL._rows = rows;

    head.innerHTML = headHTML(sl, S);
    wireHead(sl);

    if (!rows.length) {
      scroll.innerHTML = `<div class="tl-empty">No animations on this slide yet. Select an element on the canvas: it gets a row here, and clicking in that row adds an effect at that moment.</div>`;
      return;
    }

    const sc = TL.pxPerMs;
    const selIDs = state.selectedIDs || new Set();
    const tracksH = rows.length * ROW_H;

    // Ruler: step labels, click markers and second ticks.
    let ruler = `<div class="tl-ruler-start${TL.playhead ? '' : ' on'}" style="left:0;width:${START_W}px" title="Edit where things start">Start</div>`;
    for (const g of S.groups) {
      ruler += `<div class="tl-step-label ${g.kind}" style="left:${g.x - GAP}px;width:${g.w + GAP}px">`
        + (g.kind === 'click' ? `<span class="tl-click-ico" aria-hidden="true"></span>` : '')
        + `${escHTML(g.label)}<span class="tl-step-dur">${fmtS(g.end)}</span></div>`;
      const maxMs = (g.w - 4) / sc;
      for (let ms = 0; ms <= maxMs; ms += 250) {
        const major = ms % 1000 === 0;
        const half = ms % 500 === 0;
        if (!half && sc < 0.1) continue;
        ruler += `<div class="tl-tick${major ? ' major' : half ? ' half' : ''}" style="left:${g.x + ms * sc}px">${major && ms ? fmtS(ms) : ''}</div>`;
      }
    }
    ruler += `<div class="tl-step-label tail" style="left:${L.tailX - GAP}px;width:${TAIL_W + GAP}px"><span class="tl-click-ico" aria-hidden="true"></span>Next click</div>`;

    // Step bands behind the tracks.
    let bands = '';
    for (const g of S.groups) {
      bands += `<div class="tl-band ${g.kind}" style="left:${g.x}px;width:${g.w}px"></div>`;
      bands += `<div class="tl-divider" style="left:${g.x - GAP / 2}px"></div>`;
    }
    bands += `<div class="tl-divider" style="left:${L.tailX - GAP / 2}px"></div>`;
    bands += `<div class="tl-band tail" style="left:${L.tailX}px;width:${TAIL_W - 8}px"></div>`;

    // Bars.
    let bars = '';
    for (const r of rows) {
      for (const it of r.items) {
        const a = it.a;
        const sel = a === TL.sel ? ' sel' : '';
        const top = r.idx * ROW_H + 4;
        if (it.kind === 'init') {
          bars += `<div class="tl-init${sel}" data-i="${it.i}" style="left:${START_W / 2 - 7}px;top:${top + 3}px" title="${escAttr(initLabel(a))} (starting state)"></div>`;
          continue;
        }
        if (it.kind === 'orphan') {
          bars += `<div class="tl-bar orphan${sel}" data-i="${it.i}" style="left:${L.tailX + 4}px;top:${top}px;width:${TAIL_W - 16}px"
                    title="Never plays: &quot;${escAttr(a.trigger)}&quot; with no On load / On click action before it">${escHTML(actionLabel(a))} ⚠</div>`;
          continue;
        }
        const g = it.g;
        const x = g.x + it.start * sc;
        const w = Math.max(8, (it.end - it.start) * sc);
        const loop = a.type === 'spin' && a.loop;
        const trig = { auto: 'On load', click: 'On click', 'after-previous': 'After previous', 'with-previous': 'With previous' }[a.trigger] || a.trigger;
        const tip = `${actionLabel(a)} — ${trig}, ${fmtS(durOf(a))}${a.delay ? `, delay ${fmtS(a.delay)}` : ''}`;
        bars += `<div class="tl-bar ${barKind(a)}${loop ? ' loop' : ''}${sel}" data-i="${it.i}"
                  style="left:${x}px;top:${top}px;width:${w}px${loop ? `;--loop-w:${Math.max(0, g.x + g.w - x - w)}px` : ''}"
                  title="${escAttr(tip)}"><span class="tl-bar-text">${escHTML(actionLabel(a))}</span><span class="tl-grip" data-grip="1"></span></div>`;
      }
    }

    // Connectors: after-previous = elbow from the end of the batch's longest
    // member; with-previous = dashed drop from the batch leader's start.
    let paths = '';
    for (const it of S.items) {
      if (!it || it.kind !== 'step' || it.anchor == null) continue;
      const an = S.items[it.anchor];
      if (!an || an.row == null || it.row == null) continue;
      const sel = (it.a === TL.sel || an.a === TL.sel) ? ' sel' : '';
      const y1 = an.row * ROW_H + ROW_H / 2, y2 = it.row * ROW_H + ROW_H / 2;
      const x2 = it.g.x + it.start * sc;
      if (it.a.trigger === 'after-previous') {
        const x1 = an.g.x + an.end * sc;
        if (y1 === y2) {
          if (x2 - x1 > 2) paths += `<path class="tl-link after${sel}" d="M${x1},${y1} H${x2}"/>`;
        } else {
          const xm = x1 + 5;
          paths += `<path class="tl-link after${sel}" d="M${x1},${y1} H${xm} V${y2 + (y2 > y1 ? -9 : 9)} M${xm},${y2 + (y2 > y1 ? -9 : 9)} V${y2} H${Math.max(xm, x2)}"/>`;
        }
      } else {
        const x1 = an.g.x + an.start * sc;
        if (y1 !== y2) paths += `<path class="tl-link with${sel}" d="M${x1},${y1 + (y2 > y1 ? 9 : -9)} V${y2} H${x2}"/>`;
      }
    }

    // Labels.
    let labels = '';
    for (const r of rows) {
      const on = r.el && selIDs.has(r.el.id);
      labels += `<div class="tl-label${on ? ' on' : ''}${r.missing ? ' missing' : ''}${r.pending ? ' pending' : ''}" data-row="${r.idx}" style="top:${r.idx * ROW_H}px" title="${escAttr(r.pending ? r.label + ' — not animated yet; click in its row to add an effect' : r.label)}">${r.pending ? '+ ' : ''}${escHTML(r.label)}</div>`;
    }
    let rowBgs = '';
    for (const r of rows) {
      const on = r.el && selIDs.has(r.el.id);
      rowBgs += `<div class="tl-row${on ? ' on' : ''}${r.pending ? ' pending' : ''}" style="top:${r.idx * ROW_H}px">${r.pending ? '<span class="tl-row-hint">click anywhere in this row to animate it at that moment</span>' : ''}</div>`;
    }

    const prevLeft = scroll.scrollLeft, prevTop = scroll.scrollTop;
    scroll.innerHTML = `
      <div class="tl-grid" style="width:${LABEL_W + L.width}px">
        <div class="tl-corner" style="width:${LABEL_W}px">${S.orphans.length ? `<span class="tl-warn" title="Some actions never play">⚠ ${S.orphans.length} never play${S.orphans.length === 1 ? 's' : ''}</span>` : 'Element'}</div>
        <div class="tl-ruler" id="tl-ruler" style="width:${L.width}px">${ruler}</div>
        <div class="tl-labels" style="width:${LABEL_W}px;height:${tracksH}px">${labels}</div>
        <div class="tl-tracks" id="tl-tracks" style="width:${L.width}px;height:${tracksH}px">
          ${rowBgs}${bands}
          <svg class="tl-links" width="${L.width}" height="${tracksH}">
            <defs><marker id="tl-arrow" viewBox="0 0 6 6" refX="5" refY="3" markerWidth="6" markerHeight="6" orient="auto"><path d="M0,0 L6,3 L0,6 z"/></marker></defs>
            ${paths}
          </svg>
          ${bars}
          <div class="tl-ghost" id="tl-ghost">+</div>
        </div>
        <div class="tl-playhead" id="tl-playhead" style="height:${tracksH + 26}px"></div>
      </div>`;
    scroll.scrollLeft = prevLeft; scroll.scrollTop = prevTop;
    positionPlayhead();
    wireTracks(sl);
  }

  function headHTML(sl, S) {
    const a = TL.sel;
    const selIDs = state.selectedIDs ? [...state.selectedIDs] : [];
    const canAdd = selIDs.length > 0;
    const where = TL.playhead ? phLabel(S) : null;
    const opts = (typeof ACTION_TYPE_OPTIONS !== 'undefined' ? ACTION_TYPE_OPTIONS : []);
    // Name what will be animated, so the button says what it does.
    const els = targetableElements(sl);
    const first = canAdd ? els.find(e => e.id === selIDs[0]) : null;
    const shortName = el => {
      if (!el) return '';
      const n = targetSummary(el).replace(/\s*\[[^\]]*\]$/, '');
      return n.length > 22 ? n.slice(0, 21) + '…' : n;
    };
    const who = selIDs.length > 1 ? `${selIDs.length} elements` : shortName(first);
    const inStep = TL.playhead && TL.playhead.g >= 0 && TL.playhead.g < S.groups.length;
    const addWhere = inStep
      ? `in ${S.groups[TL.playhead.g].label} at ${fmtS(TL.playhead.t)} (the playhead)`
      : `on a new click (Click ${S.groups.filter(g => g.kind === 'click').length + 1})`;
    const groupsOf = [
      ['Appear', ['fade-in', 'fly-in', 'zoom-in', 'wipe']],
      ['Disappear', ['fade-out']],
      ['Change', ['move', 'move-start', 'resize', 'rotate', 'opacity', 'color', 'bg']],
      ['Other', ['spin', 'wait']],
    ];
    const addItems = groupsOf.map(([title, keys]) => {
      const btns = keys.map(k => opts.find(o => o.value === k)).filter(Boolean)
        .map(o => `<button type="button" data-tl-add="${o.value}" ${(!canAdd && o.value !== 'wait') ? 'disabled' : ''}>${escHTML(o.label)}</button>`).join('');
      return btns ? `<div class="tl-add-group">${title}</div>${btns}` : '';
    }).join('');
    let h = `
      <button type="button" class="tl-btn" id="tl-play" title="Play the timeline (Space)">${TL.playing ? '❚❚' : '▶'}</button>
      <span class="tl-where">${where ? escHTML(where) : 'Start state'}</span>
      ${TL.playhead ? `<button type="button" class="tl-btn" id="tl-reset" title="Back to the start state for editing (Esc)">✕ Reset</button>` : ''}
      <span class="tl-sep"></span>
      <div class="tl-add">
        <button type="button" class="tl-btn${canAdd ? '' : ' muted'}" id="tl-add-btn"
          title="${canAdd ? escAttr(`Add an animation to ${who}, ${addWhere}`) : 'Select an element on the canvas to animate it'}">${canAdd ? `+ Animate ${escHTML(who)} ▾` : '+ Animate… ▾'}</button>
        <div class="tl-add-list" id="tl-add-list">
          <div class="tl-add-hint">${canAdd
            ? `Animate <b>${escHTML(who)}</b> ${escHTML(addWhere)}.`
            : 'Select an element on the canvas first, then pick how it animates. Pause works without one.'}
            <br>Move the playhead first to put it at another moment.</div>
          ${addItems}
        </div>
      </div>`;
    if (a) {
      const idx = sl.actions.indexOf(a);
      const it = S.items[idx];
      const tk = actionTypeKey(a);
      const combined = a.to && actionLabel(a).includes(' + ');
      const typeOpts = (combined ? `<option selected disabled>${escHTML(actionLabel(a))}</option>` : '')
        + opts.map(o => `<option value="${o.value}" ${!combined && tk === o.value ? 'selected' : ''}>${escHTML(o.label)}</option>`).join('');
      const trig = a.trigger || 'click';
      const seg = (v, label, title) => `<button type="button" data-tl-trig="${v}" class="${trig === v ? 'active' : ''}" title="${escAttr(title)}">${label}</button>`;
      h += `
        <span class="tl-sep"></span>
        <span class="tl-edit">
          <select id="tl-type" title="Effect">${typeOpts}</select>
          <span class="tl-seg" title="When it starts">
            ${seg('auto', 'Load', 'When the slide opens')}
            ${seg('click', 'Click', 'On the next click')}
            ${seg('with-previous', 'With', 'Together with the previous action')}
            ${seg('after-previous', 'After', 'When the previous actions finish')}
            ${seg('init', 'Start', 'Starting state (instant, before anything plays)')}
          </span>
          ${trig !== 'init' ? `
          <label class="tl-num" title="Duration">⏱ <input type="number" id="tl-dur" min="0" step="0.05" value="${durOf(a) / 1000}">s</label>
          <label class="tl-num" title="Delay before it starts">+ <input type="number" id="tl-delay" min="0" step="0.05" value="${(a.delay || 0) / 1000}">s</label>
          <select id="tl-ease" title="Easing">
            ${['ease', 'linear', 'ease-in', 'ease-out', 'ease-in-out'].map(e => `<option ${(a.easing || 'ease') === e ? 'selected' : ''}>${e}</option>`).join('')}
          </select>` : ''}
          ${effectFieldsHTML(a)}
          ${a.to && a.type !== 'move-start' && (a.to.position || a.to.size || a.to.transform) && a.trigger !== 'init' ? '<span class="tl-tip">or drag it on the slide</span>' : ''}
          <button type="button" class="tl-btn danger" id="tl-del" title="Delete this action (Del)">Delete</button>
          ${it && it.kind === 'orphan' ? '<span class="tl-warn">never plays — set Load or Click</span>' : ''}
        </span>`;
    }
    return h;
  }

  // The settings specific to one effect, shown only for effects that have
  // them: direction for fly-in / wipe, loop for spin, the target values for
  // property changes.
  function effectFieldsHTML(a) {
    const out = [];
    const sel = (id, title, pairs, cur) => `<select id="${id}" title="${escAttr(title)}">${pairs.map(([v, l]) =>
      `<option value="${v}" ${cur === v ? 'selected' : ''}>${escHTML(l)}</option>`).join('')}</select>`;
    const numIn = (id, label, v, title) => `<label class="tl-num" title="${escAttr(title)}">${label} <input type="number" id="${id}" value="${v ?? ''}"></label>`;
    if (!a.to && (a.type === 'fly-in' || a.type === 'wipe')) {
      out.push(sel('tl-dir', 'Direction', [['left', 'From left'], ['right', 'From right'], ['up', 'From below'], ['down', 'From above']], a.direction || 'left'));
    }
    if (!a.to && a.type === 'spin') {
      out.push(`<label class="tl-check"><input type="checkbox" id="tl-loop" ${a.loop ? 'checked' : ''}> Loop</label>`);
    }
    const to = a.to || {};
    if (to.position && a.type !== 'move-start') {
      out.push(numIn('tl-px', 'X', to.position.x, 'End position X (px)'));
      out.push(numIn('tl-py', 'Y', to.position.y, 'End position Y (px)'));
    }
    if (to.size) {
      out.push(numIn('tl-sw', 'W', to.size.w, 'End width (px)'));
      out.push(numIn('tl-sh', 'H', to.size.h, 'End height (px)'));
      const el = targetableElements(state.currentSlide).find(e => e.id === a.target);
      const on = (a.lockRatio === true || a.lockRatio === false) ? a.lockRatio : !!(el && el.lockRatio);
      out.push(`<label class="tl-check" title="Keep the width/height ratio when resizing on the slide"><input type="checkbox" id="tl-lock" ${on ? 'checked' : ''}> Ratio</label>`);
    }
    if (to.transform && typeof to.transform.rotate === 'number') {
      out.push(numIn('tl-rot', '↻', to.transform.rotate, 'End angle (degrees)').replace('</label>', '°</label>'));
      out.push(sel('tl-rotdir', 'Which way it turns', [['shortest', 'Shortest'], ['cw', 'Clockwise'], ['ccw', 'Counter-clockwise']], a.direction || 'shortest'));
    }
    if (typeof to.opacity === 'number') {
      out.push(`<label class="tl-num" title="End opacity">Opacity <input type="range" id="tl-op" min="0" max="1" step="0.05" value="${to.opacity}"> <span id="tl-op-pct">${Math.round(to.opacity * 100)}%</span></label>`);
    }
    if (to.color) {
      out.push(`<label class="tl-num" title="End text color">Color <input type="color" id="tl-col" value="${escAttr(hex6(to.color))}"></label>`);
    }
    if (to.background) {
      out.push(`<label class="tl-num" title="End fill / background">Fill <input type="color" id="tl-bg" value="${escAttr(hex6(to.background))}"></label>`);
    }
    return out.join('');
  }

  // <input type=color> only takes #rrggbb.
  function hex6(c) {
    const m = /^#([0-9a-f]{3})$/i.exec(c || '');
    if (m) return '#' + m[1].split('').map(x => x + x).join('');
    return /^#[0-9a-f]{6}$/i.test(c || '') ? c : '#000000';
  }

  function wireEffectFields(a) {
    const $ = id => document.getElementById(id);
    const int = id => { const v = parseInt($(id).value, 10); return Number.isFinite(v) ? v : 0; };
    const on = (id, ev, fn) => { if ($(id)) $(id)[ev] = () => { fn(); commit(true); }; };
    on('tl-dir', 'onchange', () => { a.direction = $('tl-dir').value; });
    on('tl-loop', 'onchange', () => { if ($('tl-loop').checked) a.loop = true; else delete a.loop; });
    on('tl-px', 'onchange', () => { a.to.position = { ...a.to.position, x: int('tl-px') }; });
    on('tl-py', 'onchange', () => { a.to.position = { ...a.to.position, y: int('tl-py') }; });
    on('tl-sw', 'onchange', () => { a.to.size = { ...a.to.size, w: Math.max(1, int('tl-sw')) }; });
    on('tl-sh', 'onchange', () => { a.to.size = { ...a.to.size, h: Math.max(1, int('tl-sh')) }; });
    on('tl-lock', 'onchange', () => { a.lockRatio = $('tl-lock').checked; });
    on('tl-rot', 'onchange', () => { a.to.transform = { ...a.to.transform, rotate: int('tl-rot') }; });
    on('tl-rotdir', 'onchange', () => { const v = $('tl-rotdir').value; if (v === 'shortest') delete a.direction; else a.direction = v; });
    on('tl-col', 'onchange', () => { a.to.color = $('tl-col').value; });
    on('tl-bg', 'onchange', () => { a.to.background = $('tl-bg').value; });
    if ($('tl-op')) {
      // Live while dragging the slider; one history step on release.
      $('tl-op').oninput = () => {
        a.to.opacity = parseFloat($('tl-op').value);
        $('tl-op-pct').textContent = Math.round(a.to.opacity * 100) + '%';
        markDirty();
        applyPlayhead();
      };
      $('tl-op').onchange = () => commit(true);
    }
  }

  function phLabel(S) {
    const ph = TL.playhead;
    if (!ph) return '';
    if (ph.g < 0) return 'Start';
    const g = S.groups[ph.g];
    if (!g) return 'Next click (all done)';
    return `${g.label} · ${fmtS(ph.t)}`;
  }

  // ── Playhead ─────────────────────────────────────────────────────────────

  function phX() {
    const S = TL._S;
    const ph = TL.playhead;
    if (!S) return null;
    if (!ph || ph.g < 0) return START_W / 2;
    const g = S.groups[ph.g];
    if (!g) return TL._L ? TL._L.tailX + 6 : null;
    return g.x + Math.min(ph.t, g.end) * TL.pxPerMs;
  }

  function positionPlayhead() {
    const el = document.getElementById('tl-playhead');
    if (!el) return;
    const x = phX();
    if (x == null) { el.style.display = 'none'; return; }
    el.style.display = '';
    el.style.left = (LABEL_W + x) + 'px';
  }

  function xToPlayhead(x) {
    const S = TL._S, L = TL._L;
    if (!S) return null;
    if (x >= L.tailX - GAP / 2) return { g: S.groups.length, t: 0 };
    if (!S.groups.length || x < S.groups[0].x - GAP / 2) return { g: -1, t: 0 };
    for (let k = 0; k < S.groups.length; k++) {
      const g = S.groups[k];
      const next = S.groups[k + 1];
      const limit = next ? next.x - GAP / 2 : L.tailX;
      if (x < limit) {
        return { g: k, t: Math.max(0, Math.min(g.end, (x - g.x) / TL.pxPerMs)) };
      }
    }
    return { g: S.groups.length, t: 0 };
  }

  // Scrubbing only repaints the overlay; the canvas is rebuilt when preview
  // turns on or off (selection handles and step badges depend on it).
  function setPlayhead(ph) {
    const was = !!TL.playhead;
    TL.playhead = ph;
    if (ph && state.showEndState) {
      // The playhead replaces the End view; both can't drive the canvas.
      state.showEndState = false;
      const cb = document.getElementById('btn-end-state');
      if (cb) cb.checked = false;
      try { localStorage.setItem('slides.showEndState', '0'); } catch {}
    }
    if (was !== !!ph) { renderCanvas(true); renderInspector(); }
    else applyPlayhead();
    positionPlayhead();
    const where = document.querySelector('#tl-head .tl-where');
    if (where) where.textContent = ph ? phLabel(TL._S || computeSchedule([])) : 'Start state';
    const reset = document.getElementById('tl-reset');
    if (!!reset !== !!ph) render();
  }

  // Lerp helpers for the overlay.
  const num = v => { const n = parseFloat(v); return Number.isFinite(n) ? n : null; };
  const lerp = (a, b, f) => a + (b - a) * f;

  function parseT(s) {
    const out = { rotate: 0, sx: 1, sy: 1, skx: 0, sky: 0 };
    if (!s) return out;
    const r = s.match(/rotate\(([-\d.]+)deg\)/); if (r) out.rotate = parseFloat(r[1]);
    const sc = s.match(/scale\(([-\d.]+)\s*,\s*([-\d.]+)\)/); if (sc) { out.sx = parseFloat(sc[1]); out.sy = parseFloat(sc[2]); }
    const sk = s.match(/skew\(([-\d.]+)deg\s*,\s*([-\d.]+)deg\)/); if (sk) { out.skx = parseFloat(sk[1]); out.sky = parseFloat(sk[2]); }
    return out;
  }

  // shapeFill: the SVG shape a "background" (fill) action paints; null for
  // lines, image-filled shapes and other elements. Same as action-runtime.js.
  function shapeFill(node) {
    if (!node.classList.contains('el-shape')) return null;
    const s = node.querySelector(':scope > svg > :is(rect, ellipse, polygon, path)');
    if (!s || (s.getAttribute('fill') || '').startsWith('url(')) return null;
    return s;
  }

  // fold advances `cur` (numeric geometry + opacity/colors) through `list`
  // (one element's step items, in play order) up to the playhead and returns
  // the visibility multiplier from canned entrances / exits. An element whose
  // first action is an entrance is invisible until it starts.
  function fold(cur, list, gIndex, ph) {
    let show = (!list[0].a.to && ENTER.has(list[0].a.type)) ? 0 : 1;
    for (const it of list) {
      const gi = gIndex.get(it.g);
      let f;
      if (gi < ph.g) f = 1;
      else if (gi > ph.g) f = 0;
      else {
        const d = it.end - it.start;
        f = ph.t < it.start ? 0 : d <= 0 ? 1 : Math.min(1, (ph.t - it.start) / d);
      }
      if (f <= 0) continue;
      const a = it.a;
      if (a.to) {
        const to = a.to;
        if (to.position) {
          if (typeof to.position.x === 'number' && cur.left != null) cur.left = lerp(cur.left, to.position.x, f);
          if (typeof to.position.y === 'number' && cur.top != null) cur.top = lerp(cur.top, to.position.y, f);
        }
        if (to.size) {
          if (typeof to.size.w === 'number' && cur.width != null) cur.width = lerp(cur.width, to.size.w, f);
          if (typeof to.size.h === 'number' && cur.height != null) cur.height = lerp(cur.height, to.size.h, f);
        }
        if (to.transform) {
          const t = to.transform;
          if (typeof t.rotate === 'number') {
            const r0 = cur.rotate;
            const cw = ((t.rotate - r0) % 360 + 360) % 360;
            const ccw = cw === 0 ? 0 : cw - 360;
            const dir = a.direction || 'shortest';
            const delta = dir === 'cw' ? (cw === 0 ? 360 : cw) : dir === 'ccw' ? (cw === 0 ? -360 : ccw) : (cw <= 180 ? cw : ccw);
            cur.rotate = r0 + delta * f;
          }
          if (t.scale) {
            if (t.scale.x) cur.sx = lerp(cur.sx, t.scale.x, f);
            if (t.scale.y) cur.sy = lerp(cur.sy, t.scale.y, f);
          }
          if (t.skew) {
            if (t.skew.x) cur.skx = lerp(cur.skx, t.skew.x, f);
            if (t.skew.y) cur.sky = lerp(cur.sky, t.skew.y, f);
          }
        }
        if (typeof to.opacity === 'number') cur.opacity = lerp(cur.opacity, to.opacity, f);
        if (to.color && f >= 0.5) cur.color = to.color;
        if (to.background && f >= 0.5) cur.background = to.background;
      } else if (ENTER.has(a.type)) {
        show = Math.max(show, f);
      } else if (EXIT.has(a.type)) {
        show = Math.min(show, 1 - f);
      } else if (a.type === 'spin' && f < 1) {
        cur.rotate += 360 * f;
      }
    }
    return show;
  }

  function stepOrder(S) {
    const gIndex = new Map(S.groups.map((g, k) => [g, k]));
    const order = S.items.filter(it => it && it.kind === 'step' && it.a.type !== 'wait')
      .sort((p, q) => (gIndex.get(p.g) - gIndex.get(q.g)) || (p.i - q.i));
    return { gIndex, order };
  }

  // applyPlayhead paints the canvas as it would look at the playhead. Runs
  // synchronously at the end of every renderCanvas, so it never flashes the
  // start state. Elements not touched by any action are left alone.
  function applyPlayhead() {
    const ph = TL.playhead;
    const scaler = document.getElementById('canvas-scaler');
    if (!scaler) return;
    scaler.classList.toggle('tl-previewing', !!ph);
    updateMomentBanner();
    if (!ph) return;
    const sl = state.currentSlide;
    const actions = (sl && Array.isArray(sl.actions)) ? sl.actions : [];
    if (!actions.length) return;
    const S = computeSchedule(actions);
    const gIndex = new Map(S.groups.map((g, k) => [g, k]));
    const order = S.items.filter(it => it && it.kind === 'step' && it.a.type !== 'wait')
      .sort((p, q) => (gIndex.get(p.g) - gIndex.get(q.g)) || (p.i - q.i));
    const byTarget = new Map();
    for (const it of order) {
      if (!byTarget.has(it.a.target)) byTarget.set(it.a.target, []);
      byTarget.get(it.a.target).push(it);
    }
    for (const [id, list] of byTarget) {
      const node = scaler.querySelector(`.el[data-id="${CSS.escape(id)}"]`);
      if (!node) continue;
      if (!node.__tlBase) {
        node.__tlBase = {
          left: node.style.left, top: node.style.top, width: node.style.width, height: node.style.height,
          transform: node.style.transform, opacity: node.style.opacity, color: node.style.color,
          background: shapeFill(node) ? (node.style.getPropertyValue('--shape-fill').trim() || shapeFill(node).getAttribute('fill') || '') : node.style.background,
          visibility: node.style.visibility,
        };
      }
      const b = node.__tlBase;
      const tf = parseT(b.transform);
      const cur = {
        left: num(b.left), top: num(b.top), width: num(b.width), height: num(b.height),
        rotate: tf.rotate, sx: tf.sx, sy: tf.sy, skx: tf.skx, sky: tf.sky,
        opacity: b.opacity === '' ? 1 : (num(b.opacity) ?? 1),
        color: b.color, background: b.background,
      };
      const show = fold(cur, list, gIndex, ph);
      if (cur.left != null) node.style.left = cur.left + 'px';
      if (cur.top != null) node.style.top = cur.top + 'px';
      if (cur.width != null) node.style.width = cur.width + 'px';
      if (cur.height != null) node.style.height = cur.height + 'px';
      node.style.transform = `rotate(${cur.rotate}deg) scale(${cur.sx},${cur.sy}) skew(${cur.skx}deg,${cur.sky}deg)`;
      node.style.opacity = String(cur.opacity * show);
      if (cur.color) node.style.color = cur.color;
      if (cur.background) {
        if (shapeFill(node)) { node.classList.add('shape-fill-var'); node.style.setProperty('--shape-fill', cur.background); }
        else node.style.background = cur.background;
      }
      node.style.visibility = show <= 0 ? 'hidden' : b.visibility;
    }
  }

  // ── Editing a moment on the canvas ──────────────────────────────────────
  //
  // With the playhead on a moment, the canvas edits that moment: dragging,
  // resizing, rotating or nudging an element sets where it is *then*. That
  // writes the destination of the element's action that ends at (or is
  // selected for) that moment, or creates a new Move there. The element's
  // start state is never touched — that's edited with no playhead.

  function editingMoment() {
    const ph = TL.playhead;
    return !!ph && ph.g >= 0 && !!state.currentSlide;
  }

  function baseGeom(el) {
    const p = visiblePos(el), sz = visibleSize(el), t = el.transform || {};
    return {
      left: p.x, top: p.y, width: sz.w, height: sz.h,
      rotate: t.rotate || 0, sx: (t.scale && t.scale.x) || 1, sy: (t.scale && t.scale.y) || 1,
      skx: (t.skew && t.skew.x) || 0, sky: (t.skew && t.skew.y) || 0,
      opacity: typeof el.opacity === 'number' ? el.opacity : 1, color: '', background: '',
    };
  }

  // Geometry of `el` at the playhead.
  function geomAt(el) {
    const cur = baseGeom(el);
    const sl = state.currentSlide;
    const S = computeSchedule((sl && sl.actions) || []);
    const { gIndex, order } = stepOrder(S);
    const list = order.filter(it => it.a.target === el.id);
    if (list.length && TL.playhead) fold(cur, list, gIndex, TL.playhead);
    return { x: Math.round(cur.left), y: Math.round(cur.top), w: Math.round(cur.width), h: Math.round(cur.height), rot: cur.rotate, sx: cur.sx, sy: cur.sy };
  }

  // Handles and ghosts ask for this: null = draw at the start state.
  function momentGeom(el) {
    if (!editingMoment() || !el) return null;
    return geomAt(el);
  }

  const hasKey = (a, key) => !!a.to && (key === 'rotate' ? !!(a.to.transform && typeof a.to.transform.rotate === 'number') : !!a.to[key]);

  // The action a canvas gesture at the playhead should write into; created
  // (a Move at the playhead) when there is none. Afterwards the playhead
  // sits at the action's end, so the canvas shows what's being set.
  function momentAction(el, key) {
    const sl = state.currentSlide;
    const acts = ensureSlideActionsArray(sl);
    const S = computeSchedule(acts);
    const ph = TL.playhead;
    let a = null;
    const s0 = TL.sel;
    if (s0 && s0.target === el.id && s0.trigger !== 'init' && s0.type !== 'wait' && s0.type !== 'move-start' && (s0.to || !s0.type) && acts.includes(s0)) a = s0;
    if (!a && ph.g < S.groups.length) {
      const hits = S.groups[ph.g].items.filter(it => it.a.target === el.id && it.a.to && it.a.type !== 'move-start' && it.start <= ph.t + 1 && it.end >= ph.t - 1);
      const h = hits.filter(it => hasKey(it.a, key)).pop() || hits.pop();
      if (h) a = h.a;
    }
    if (!a) {
      a = { target: el.id, trigger: 'click', duration: 500, to: {} };
      if (!(ph.g < S.groups.length && insertInGroup(acts, S, ph.g, a, ph.t))) acts.push(a);
    }
    if (!a.to) a.to = {};
    TL.sel = a;
    const S2 = computeSchedule(acts);
    const it = S2.items[acts.indexOf(a)];
    if (it && it.kind === 'step') TL.playhead = { g: S2.groups.indexOf(it.g), t: it.end };
    return a;
  }

  function afterMomentEdit(moved) {
    if (moved) { commitDirty(); renderInspector(); }
    else { popHistoryIfUnchanged(); renderCanvas(); }
    render();
  }

  function momentDrag(ev, el) {
    if (!editingMoment()) return false;
    if (el.lockPosition) return true;
    pushHistory();
    const x0 = ev.clientX, y0 = ev.clientY;
    let a = null, o = null, moved = false;
    const move = e => {
      if (!moved) {
        const dx = e.clientX - x0, dy = e.clientY - y0;
        if (dx * dx + dy * dy < 16) return;
        moved = true;
        a = momentAction(el, 'position');
        o = geomAt(el);
      }
      let nx = Math.round(o.x + (e.clientX - x0) / state.scale);
      let ny = Math.round(o.y + (e.clientY - y0) / state.scale);
      let guides = [];
      if (!e.altKey) {
        const sn = snapPosition(el, nx, ny, { w: o.w, h: o.h, includeSelfRect: true });
        nx = sn.x; ny = sn.y; guides = sn.guides;
      }
      a.to.position = { x: nx, y: ny };
      markDirty();
      renderCanvasRAF(true, () => drawGuides(guides));
    };
    const up = () => {
      document.removeEventListener('mousemove', move);
      document.removeEventListener('mouseup', up);
      drawGuides([]);
      afterMomentEdit(moved);
    };
    document.addEventListener('mousemove', move);
    document.addEventListener('mouseup', up);
    return true;
  }

  function momentResize(ev, el, dir) {
    if (!editingMoment()) return false;
    ev.stopPropagation();
    ev.preventDefault();
    pushHistory();
    const a = momentAction(el, 'size');
    const o = geomAt(el);
    const x0 = ev.clientX, y0 = ev.clientY;
    let moved = false;
    const move = e => {
      moved = true;
      const dx = (e.clientX - x0) / state.scale, dy = (e.clientY - y0) / state.scale;
      let x = o.x, y = o.y, w = o.w, h = o.h;
      if (dir.includes('r')) w = o.w + dx;
      if (dir.includes('l')) { w = o.w - dx; x = o.x + dx; }
      if (dir.includes('b')) h = o.h + dy;
      if (dir.includes('t')) { h = o.h - dy; y = o.y + dy; }
      const corner = dir.length === 2;
      if ((el.lockRatio || (e.shiftKey && corner)) && o.w > 0 && o.h > 0) {
        const ratio = o.w / o.h;
        if (dir === 'l' || dir === 'r' || (corner && Math.abs(dx / o.w) > Math.abs(dy / o.h))) h = w / ratio;
        else w = h * ratio;
        if (dir.includes('l')) x = o.x + o.w - w;
        if (dir.includes('t')) y = o.y + o.h - h;
      }
      w = Math.max(10, Math.round(w)); h = Math.max(10, Math.round(h));
      a.to.size = { w, h };
      if (Math.round(x) !== o.x || Math.round(y) !== o.y || a.to.position) a.to.position = { x: Math.round(x), y: Math.round(y) };
      markDirty();
      renderCanvasRAF(true);
    };
    const up = () => {
      document.removeEventListener('mousemove', move);
      document.removeEventListener('mouseup', up);
      afterMomentEdit(moved);
    };
    document.addEventListener('mousemove', move);
    document.addEventListener('mouseup', up);
    renderCanvas(true);
    return true;
  }

  function momentRotate(ev, el) {
    if (!editingMoment()) return false;
    ev.stopPropagation();
    ev.preventDefault();
    pushHistory();
    const a = momentAction(el, 'rotate');
    const o = geomAt(el);
    const r = document.getElementById('canvas-scaler').getBoundingClientRect();
    const cx = r.left + (o.x + o.w / 2) * state.scale, cy = r.top + (o.y + o.h / 2) * state.scale;
    const a0 = Math.atan2(ev.clientY - cy, ev.clientX - cx);
    let moved = false;
    const move = e => {
      moved = true;
      let deg = o.rot + (Math.atan2(e.clientY - cy, e.clientX - cx) - a0) * 180 / Math.PI;
      if (e.shiftKey) deg = Math.round(deg / 15) * 15;
      a.to.transform = Object.assign({}, a.to.transform, { rotate: Math.round(deg) });
      markDirty();
      renderCanvasRAF(true);
    };
    const up = () => {
      document.removeEventListener('mousemove', move);
      document.removeEventListener('mouseup', up);
      afterMomentEdit(moved);
    };
    document.addEventListener('mousemove', move);
    document.addEventListener('mouseup', up);
    renderCanvas(true);
    return true;
  }

  // Arrow-key nudge at a moment. Returns true when handled.
  function momentNudge(el, dx, dy) {
    if (!editingMoment() || el.lockPosition) return false;
    const a = momentAction(el, 'position');
    const o = geomAt(el);
    a.to.position = { x: o.x + dx, y: o.y + dy };
    scheduleRender();
    return true;
  }

  function exitMoment() {
    if (!TL.playhead) return false;
    stopPlay();
    setPlayhead(null);
    return true;
  }

  function updateMomentBanner() {
    const area = document.getElementById('canvas-area');
    const banner = document.getElementById('moment-banner');
    const on = editingMoment();
    if (area) area.classList.toggle('moment-mode', on);
    if (!banner) return;
    banner.hidden = !on;
    if (!on) return;
    const S = computeSchedule((state.currentSlide && state.currentSlide.actions) || []);
    const text = `Showing ${phLabel(S)} · drag an element to set where it is at this moment`;
    if (banner.dataset.text !== text) {
      banner.dataset.text = text;
      banner.innerHTML = `<span>Showing <b>${escHTML(phLabel(S))}</b> · drag an element to set where it is at this moment</span>
        <button type="button" id="moment-exit" title="Back to editing where things start (Esc)">Back to start</button>`;
      banner.querySelector('#moment-exit').onclick = exitMoment;
    }
  }

  // ── Timeline playback ────────────────────────────────────────────────────

  function stopPlay() {
    if (TL.playing) cancelAnimationFrame(TL.playing);
    TL.playing = null;
    const btn = document.getElementById('tl-play');
    if (btn) btn.textContent = '▶';
  }

  function togglePlay() {
    if (TL.playing) { stopPlay(); return; }
    const S = TL._S;
    if (!S || !S.groups.length) return;
    let ph = TL.playhead;
    const last = S.groups.length - 1;
    if (!ph || ph.g < 0 || ph.g > last || (ph.g === last && ph.t >= S.groups[last].end)) ph = { g: 0, t: 0 };
    let g = ph.g, t = ph.t, pause = 0, prev = performance.now();
    const btn = document.getElementById('tl-play');
    if (btn) btn.textContent = '❚❚';
    const tick = now => {
      const dt = now - prev; prev = now;
      if (pause > 0) {
        pause -= dt;
        if (pause <= 0) { g++; t = 0; }
      } else {
        t += dt;
        const grp = S.groups[g];
        if (t >= grp.end) {
          t = grp.end;
          if (g >= last) { setPlayhead({ g, t }); stopPlay(); return; }
          pause = 600; // a beat for the "click"
        }
      }
      setPlayhead({ g, t });
      TL.playing = requestAnimationFrame(tick);
    };
    TL.playing = requestAnimationFrame(tick);
  }

  // ── Editing ──────────────────────────────────────────────────────────────

  function commit(full) {
    markDirty();
    if (full) renderInspector();
    renderCanvas(true);
    render();
  }

  // Remove a leader cleanly: its first follower takes over the trigger so the
  // rest of the step doesn't silently attach to a different step.
  function detach(actions, i) {
    const a = actions[i];
    if (isLeader(a)) {
      const nxt = actions.slice(i + 1).find(x => x.trigger !== 'init');
      if (nxt && isFollower(nxt)) nxt.trigger = a.trigger;
    }
    actions.splice(i, 1);
  }

  // Choose with/after + delay for an action placed at `ms` inside a batch
  // context (start of the current batch, end of its longest member).
  function placeFollower(a, ms, ctxStart, ctxEnd) {
    if (ms >= ctxEnd) { a.trigger = 'after-previous'; setDelay(a, ms - ctxEnd); }
    else { a.trigger = 'with-previous'; setDelay(a, Math.max(0, ms - ctxStart)); }
  }

  function setDelay(a, ms) {
    ms = Math.max(0, Math.round(ms / SNAP_MS) * SNAP_MS);
    if (ms) a.delay = ms; else delete a.delay;
  }

  // Insert `a` at the end of group k (in list order) starting at `ms`.
  function insertInGroup(actions, S, k, a, ms) {
    const g = S.groups[k];
    const lastIt = g.items[g.items.length - 1];
    if (!lastIt) return false;
    if (g.kind === 'load' && ms < lastIt.after.batchStart) {
      a.trigger = 'auto'; setDelay(a, ms);
    } else {
      placeFollower(a, ms, lastIt.after.batchStart, lastIt.after.batchEnd);
    }
    actions.splice(lastIt.i + 1, 0, a);
    return true;
  }

  // place: { g, t } inside a step, { g: groups.length } = a new click;
  // undefined = wherever the playhead is.
  function addEffect(typeKey, idsIn, place) {
    const sl = state.currentSlide;
    if (!sl) return;
    const actions = ensureSlideActionsArray(sl);
    const els = targetableElements(sl);
    const ids = idsIn || (state.selectedIDs ? [...state.selectedIDs] : []);
    const targets = typeKey === 'wait' ? [null] : ids.map(id => els.find(e => e.id === id)).filter(Boolean);
    if (typeKey !== 'wait' && idsIn) selectOnly(targets[0] ? targets[0].id : null, { skipGroup: true });
    if (!targets.length) return;
    let made = null;
    targets.forEach((el, n) => {
      const a = defaultSlideActionFor(sl, el, typeKey);
      if (typeKey === 'wait') a.target = '';
      const S = computeSchedule(actions);
      const ph = place !== undefined ? place : TL.playhead;
      if (n > 0 && made) {
        // Extra selected elements animate together with the first one.
        a.trigger = 'with-previous'; delete a.delay;
        actions.splice(actions.indexOf(made) + n, 0, a);
        return;
      }
      if (ph && ph.g >= 0 && S.groups[ph.g] && insertInGroup(actions, S, ph.g, a, ph.t)) {
        made = a;
        return;
      }
      a.trigger = 'click';
      delete a.delay;
      actions.push(a);
      made = a;
    });
    TL.sel = made;
    if (made) {
      const S = computeSchedule(actions);
      const it = S.items[actions.indexOf(made)];
      if (it && it.kind === 'step') TL.playhead = { g: S.groups.indexOf(it.g), t: it.end };
    }
    commit(true);
  }

  function wireHead(sl) {
    const $ = id => document.getElementById(id);
    if ($('tl-play')) $('tl-play').onclick = togglePlay;
    if ($('tl-reset')) $('tl-reset').onclick = () => { stopPlay(); setPlayhead(null); };
    const addWrap = document.querySelector('#tl-head .tl-add');
    if ($('tl-add-btn')) $('tl-add-btn').onclick = e => {
      e.stopPropagation();
      addWrap.classList.toggle('open');
      if (addWrap.classList.contains('open')) {
        const close = ev => {
          if (addWrap.contains(ev.target) && !ev.target.matches('[data-tl-add]')) return;
          addWrap.classList.remove('open');
          document.removeEventListener('mousedown', close, true);
        };
        document.addEventListener('mousedown', close, true);
      }
    };
    document.querySelectorAll('#tl-head [data-tl-add]').forEach(b => {
      b.onclick = () => { addWrap.classList.remove('open'); addEffect(b.dataset.tlAdd); };
    });
    const a = TL.sel;
    if (!a) return;
    const actions = sl.actions;
    if ($('tl-type')) $('tl-type').onchange = () => {
      const i = actions.indexOf(a);
      if (i < 0) return;
      const next = convertSlideActionType(a, $('tl-type').value, sl);
      actions[i] = next; TL.sel = next;
      commit(true);
    };
    document.querySelectorAll('#tl-head [data-tl-trig]').forEach(b => {
      b.onclick = () => {
        const v = b.dataset.tlTrig;
        if (v === a.trigger) return;
        if (v === 'init' && !a.to) {
          // Canned effects have no meaning as a starting state; "hidden at
          // start" is what authors want from an entrance.
          a.to = { opacity: ENTER.has(a.type) ? 0 : 1 };
          delete a.type; delete a.direction; delete a.loop;
        }
        a.trigger = v;
        commit(true);
      };
    });
    const sec = id => { const v = parseFloat($(id).value); return Number.isFinite(v) ? Math.max(0, Math.round(v * 1000)) : 0; };
    if ($('tl-dur')) $('tl-dur').onchange = () => { a.duration = sec('tl-dur'); commit(true); };
    if ($('tl-delay')) $('tl-delay').onchange = () => { const v = sec('tl-delay'); if (v) a.delay = v; else delete a.delay; commit(true); };
    if ($('tl-ease')) $('tl-ease').onchange = () => {
      const v = $('tl-ease').value;
      if (v && v !== 'ease') a.easing = v; else delete a.easing;
      commit(true);
    };
    if ($('tl-del')) $('tl-del').onclick = () => deleteSelected();
    wireEffectFields(a);
  }

  function deleteSelected() {
    const sl = state.currentSlide;
    const a = TL.sel;
    if (!sl || !a) return;
    const i = sl.actions.indexOf(a);
    if (i < 0) return;
    detach(sl.actions, i);
    TL.sel = null;
    commit(true);
  }

  function selectAction(a) {
    TL.sel = a;
    // Show the result of the action: playhead at its end (start state for
    // starting-state markers).
    const S = computeSchedule(state.currentSlide.actions);
    const it = S.items[state.currentSlide.actions.indexOf(a)];
    if (it && it.kind === 'step') setPlayhead({ g: S.groups.indexOf(it.g), t: it.end });
    else if (it && it.kind === 'init') setPlayhead(null);
    if (a && a.target) {
      selectOnly(a.target, { skipGroup: true });
      renderCanvas(true);
      renderInspector();
    }
    render();
  }

  function wireTracks(sl) {
    const tracks = document.getElementById('tl-tracks');
    const ruler = document.getElementById('tl-ruler');
    if (!tracks || !ruler) return;

    // Ruler: click / drag to move the playhead.
    ruler.onmousedown = e => {
      e.preventDefault();
      stopPlay();
      const box = ruler.getBoundingClientRect();
      if (TL.sel) { TL.sel = null; render(); }
      // The Start column is the start state itself (what dragging edits when
      // no moment is chosen), not a separate "before load" moment.
      const move = ev => { const ph = xToPlayhead(ev.clientX - box.left); setPlayhead(ph && ph.g < 0 ? null : ph); };
      move(e);
      const up = () => { document.removeEventListener('mousemove', move); document.removeEventListener('mouseup', up); };
      document.addEventListener('mousemove', move);
      document.addEventListener('mouseup', up);
    };

    document.querySelectorAll('#tl-scroll .tl-label').forEach(l => {
      l.onclick = () => {
        const r = TL._rows[+l.dataset.row];
        if (!r || !r.el) return;
        selectOnly(r.el.id, { skipGroup: true });
        renderCanvas(true); renderInspector(); render();
      };
    });

    tracks.querySelectorAll('.tl-init').forEach(d => {
      d.onmousedown = e => { e.preventDefault(); e.stopPropagation(); selectAction(sl.actions[+d.dataset.i]); };
    });

    tracks.querySelectorAll('.tl-bar').forEach(bar => {
      bar.onmousedown = e => {
        if (e.button !== 0) return;
        e.preventDefault(); e.stopPropagation();
        stopPlay();
        const a = sl.actions[+bar.dataset.i];
        if (!a) return;
        selectAction(a); // also when already selected: jump to its end again
        if (bar.classList.contains('orphan')) return;
        startBarDrag(e, a, !!e.target.dataset.grip);
      };
    });

    // Empty track space: a "+" follows the pointer; clicking adds an effect
    // for that row's element at that moment.
    const ghost = document.getElementById('tl-ghost');
    const spot = e => {
      const box = tracks.getBoundingClientRect();
      const x = e.clientX - box.left, y = e.clientY - box.top;
      const row = TL._rows[Math.floor(y / ROW_H)];
      if (!row || x < START_W) return null;
      return { x, row };
    };
    tracks.onmousemove = e => {
      if (!ghost) return;
      const sp = !e.target.closest('.tl-bar, .tl-init') && spot(e);
      if (!sp) { ghost.style.display = 'none'; return; }
      ghost.style.display = '';
      ghost.style.left = (sp.x - 9) + 'px';
      ghost.style.top = (sp.row.idx * ROW_H + 5) + 'px';
    };
    tracks.onmouseleave = () => { if (ghost) ghost.style.display = 'none'; };
    tracks.onmousedown = e => {
      if (e.target.closest('.tl-bar, .tl-init') || e.button !== 0) return;
      const sp = spot(e);
      TL.sel = null;
      if (!sp) {
        const box = tracks.getBoundingClientRect();
        if (e.clientX - box.left < START_W) { stopPlay(); setPlayhead(null); }
        render();
        return;
      }
      e.preventDefault();
      stopPlay();
      const place = xToPlayhead(sp.x) || { g: 0, t: 0 };
      if (place.g >= 0 && place.g < (TL._S.groups.length)) place.t = Math.round(place.t / SNAP_MS) * SNAP_MS;
      const row = sp.row;
      if (row.el) { selectOnly(row.el.id, { skipGroup: true }); renderInspector(); }
      setPlayhead(place.g < 0 ? { g: 0, t: 0 } : place);
      render();
      openRowMenu(e.clientX, e.clientY, row, place.g < 0 ? { g: 0, t: 0 } : place);
    };
  }

  function placeText(place) {
    const S = TL._S;
    if (place && place.g >= 0 && S.groups[place.g]) return `in ${S.groups[place.g].label} at ${fmtS(place.t)}`;
    return `on a new click (Click ${S.groups.filter(g => g.kind === 'click').length + 1})`;
  }

  function closeRowMenu() {
    const m = document.getElementById('tl-pop');
    if (m) m.remove();
    document.removeEventListener('mousedown', TL._popClose, true);
    document.removeEventListener('keydown', TL._popKey, true);
  }

  function openRowMenu(cx, cy, row, place) {
    closeRowMenu();
    const opts = (typeof ACTION_TYPE_OPTIONS !== 'undefined' ? ACTION_TYPE_OPTIONS : []);
    const isWait = row.key === '__wait';
    const name = isWait ? 'a pause' : (row.el ? targetSummary(row.el).replace(/\s*\[[^\]]*\]$/, '') : '');
    const groupsOf = isWait ? [['', ['wait']]] : [
      ['Appear', ['fade-in', 'fly-in', 'zoom-in', 'wipe']],
      ['Disappear', ['fade-out']],
      ['Change', ['move', 'move-start', 'resize', 'rotate', 'opacity', 'color', 'bg']],
      ['Other', ['spin', 'wait']],
    ];
    const items = groupsOf.map(([title, keys]) =>
      (title ? `<div class="tl-add-group">${title}</div>` : '') +
      keys.map(k => opts.find(o => o.value === k)).filter(Boolean)
        .map(o => `<button type="button" data-k="${o.value}">${escHTML(o.label)}</button>`).join('')).join('');
    const m = document.createElement('div');
    m.id = 'tl-pop';
    m.className = 'tl-add-list tl-pop';
    m.innerHTML = `<div class="tl-add-hint">${isWait ? 'Add a pause' : `Animate <b>${escHTML(name)}</b>`} ${escHTML(placeText(place))}</div>${items}`;
    document.body.appendChild(m);
    // Open above the click (the pane sits at the bottom of the window).
    const r = m.getBoundingClientRect();
    m.style.left = Math.max(8, Math.min(cx, innerWidth - r.width - 8)) + 'px';
    m.style.top = Math.max(8, cy - r.height - 8) + 'px';
    m.querySelectorAll('button[data-k]').forEach(b => {
      b.onclick = () => {
        closeRowMenu();
        const ids = b.dataset.k === 'wait' ? [] : row.el ? [row.el.id] : [];
        addEffect(b.dataset.k, ids, place);
      };
    });
    TL._popClose = ev => { if (!m.contains(ev.target)) closeRowMenu(); };
    TL._popKey = ev => { if (ev.key === 'Escape') { ev.stopPropagation(); closeRowMenu(); } };
    setTimeout(() => {
      document.addEventListener('mousedown', TL._popClose, true);
      document.addEventListener('keydown', TL._popKey, true);
    });
  }

  // Drag a bar: body = retime (start mode follows the drop point), edge =
  // duration. Crossing into another step moves the action there on drop.
  function startBarDrag(e, a, isGrip) {
    const sl = state.currentSlide;
    const sc = TL.pxPerMs;
    const x0 = e.clientX;
    const S0 = TL._S;
    const it0 = S0.items[sl.actions.indexOf(a)];
    if (!it0 || it0.kind !== 'step') return;
    const origDur = durOf(a);
    const origStart = it0.start;
    const origTrig = a.trigger, origDelay = a.delay;
    const homeK = S0.groups.indexOf(it0.g);
    const tracks = document.getElementById('tl-tracks');
    const tracksLeft = tracks.getBoundingClientRect().left;
    let moved = false;
    let dropK = homeK;

    const move = ev => {
      const dx = ev.clientX - x0;
      if (!moved && Math.abs(dx) < 3) return;
      moved = true;
      if (isGrip) {
        a.duration = Math.max(0, Math.round((origDur + dx / sc) / SNAP_MS) * SNAP_MS);
        render();
        applyPlayhead();
        return;
      }
      // Which step is the pointer over?
      const ph = xToPlayhead(ev.clientX - tracksLeft);
      const S = TL._S;
      const overTail = (ev.clientX - tracksLeft) >= TL._L.tailX - GAP / 2;
      dropK = overTail ? 'tail' : (ph && ph.g >= 0 ? ph.g : homeK);
      document.querySelectorAll('#tl-tracks .tl-band').forEach(b => b.classList.remove('drop'));
      if (dropK !== homeK) {
        const bands = document.querySelectorAll('#tl-tracks .tl-band');
        const band = dropK === 'tail' ? bands[bands.length - 1] : bands[dropK];
        if (band) band.classList.add('drop');
        a.trigger = origTrig; if (origDelay) a.delay = origDelay; else delete a.delay;
        return;
      }
      // Retime inside the home step.
      let ms = Math.max(0, origStart + dx / sc);
      const it = S.items[sl.actions.indexOf(a)];
      if (isLeader(a)) {
        setDelay(a, ms);
      } else {
        // Snap to the batch's start/end so "exactly with" / "exactly after"
        // are easy to hit.
        if (Math.abs((ms - it.ctxEnd) * sc) < SNAP_PX) ms = it.ctxEnd;
        else if (Math.abs((ms - it.ctxStart) * sc) < SNAP_PX) ms = it.ctxStart;
        placeFollower(a, ms, it.ctxStart, it.ctxEnd);
      }
      render();
      applyPlayhead();
    };
    const up = ev => {
      document.removeEventListener('mousemove', move);
      document.removeEventListener('mouseup', up);
      if (!moved) return;
      if (!isGrip && dropK !== homeK) {
        const targetGroup = dropK === 'tail' ? null : S0.groups[dropK];
        const leaderRef = targetGroup ? (targetGroup.kind === 'load' ? 'load' : targetGroup.leader) : null;
        detach(sl.actions, sl.actions.indexOf(a));
        const S2 = computeSchedule(sl.actions);
        const k = leaderRef === 'load' ? S2.groups.findIndex(g => g.kind === 'load')
          : leaderRef ? S2.groups.findIndex(g => g.leader === leaderRef) : -1;
        const ph = xToPlayhead(ev.clientX - tracksLeft);
        const ms = ph && ph.g >= 0 ? Math.max(0, (ev.clientX - tracksLeft - (S0.groups[ph.g] || { x: 0 }).x) / sc) : 0;
        if (k < 0 || !insertInGroup(sl.actions, S2, k, a, ms)) {
          a.trigger = 'click'; delete a.delay;
          sl.actions.push(a);
        }
      }
      commit(true);
    };
    document.addEventListener('mousemove', move);
    document.addEventListener('mouseup', up);
  }

  // ── Wiring ───────────────────────────────────────────────────────────────

  function init() {
    const body = document.getElementById('timeline-body');
    if (!body) return;
    body.tabIndex = 0;
    body.addEventListener('keydown', e => {
      if (e.target.matches('input, select, textarea')) return;
      if (e.key === 'Delete' || e.key === 'Backspace') {
        if (TL.sel) { e.preventDefault(); e.stopPropagation(); deleteSelected(); }
      } else if (e.key === ' ') {
        e.preventDefault(); e.stopPropagation(); togglePlay();
      } else if (e.key === 'Escape') {
        e.stopPropagation();
        stopPlay();
        if (TL.sel) { TL.sel = null; render(); } else setPlayhead(null);
      }
    });
    // Ctrl/⌘ + wheel zooms the time axis.
    body.addEventListener('wheel', e => {
      if (!(e.ctrlKey || e.metaKey)) return;
      e.preventDefault();
      TL.pxPerMs = Math.max(0.03, Math.min(0.6, TL.pxPerMs * (e.deltaY < 0 ? 1.15 : 1 / 1.15)));
      render();
    }, { passive: false });
  }

  // Called by editor.js when the slide changes.
  function onSlideChange() {
    stopPlay();
    TL.playhead = null;
    TL.sel = null;
    scheduleRender();
  }

  window.Timeline = {
    init, render, scheduleRender, applyPlayhead, onSlideChange, computeSchedule,
    momentGeom, momentDrag, momentResize, momentRotate, momentNudge, exitMoment, editingMoment,
  };
})();
