// offline-cache.js — opt-in "offline-ready" mode for the viewer and presenter.
//
// Normally the viewer keeps only a handful of neighbour slides in memory and
// the presenter fetches every slide on demand, so a presenter who loses the
// connection mid-talk can no longer change slides. This mode (toggled with
// `O`, or opened as `?preload` / `#preload`) downloads the whole deck up front:
//
//   - every visible slide: its JSON (title, notes, transition), the live HTML
//     and the print/thumbnail HTML;
//   - every same-origin /assets/ file those slides reference (images, video,
//     audio, recordings, background url()s), held in memory as blob: URLs and
//     swapped into the slide HTML when it is handed out. The HTTP cache can't
//     be relied on here: /assets/ carries no Cache-Control, and /static/ is
//     no-cache, so offline revalidation would fail;
//   - the heavy renderer libraries (via the page's loadLib callback), the Prism
//     grammars the slides use, and every webfont the page declares;
//   - the last run of every terminal element (/api/terminal/output). While the
//     mode is on, a finished run refreshes that output and its slide's HTML
//     (which bakes the output and any files the run produced).
//
// It also keeps navigation working while the server is unreachable:
//   - send() queues the presenter position for the server, latest-wins, and
//     retries until the server accepts it, so remote viewers snap to the right
//     slide as soon as the connection returns;
//   - every local move is also posted on a BroadcastChannel, so the presenter
//     window and the (screen-shared) viewer window keep following each other
//     without the server;
//   - isEcho() filters the server's echo of moves this browser already made,
//     so a late echo can't drag the slide back during rapid navigation.
//
// The mode is per tab (sessionStorage, survives reload) and synced across the
// open viewer/presenter tabs. Nothing here runs until it is switched on.
//
// Page API:
//   SlidesOffline.init({ loadLib, onToggle, onGoto, persistentBadge })
//   SlidesOffline.active()             -> bool
//   SlidesOffline.toggle()
//   SlidesOffline.sync(ids)            -> (re)download these slides when active
//   SlidesOffline.getSlide(id)         -> Promise<{ slideData, html, thumb }>
//   SlidesOffline.terminal(slide, el)  -> cached last run, null (never ran),
//                                         undefined (not cached)
//   SlidesOffline.send(state, sender)  -> state {index, step, blank};
//                                         sender(state, signal) -> Promise<Response>
//   SlidesOffline.pending()            -> a position is still waiting for the server
//   SlidesOffline.isEcho(state)        -> true for the server echo of a local move
(function () {
  'use strict';
  if (window.SlidesOffline) return;

  const STORE_KEY = 'slides:offline';
  const CHANNEL = 'gopherence-offline';
  const CONCURRENCY = 4;
  const MAX_ASSET_BYTES = 64 << 20;  // bigger media is left to the network
  const SEND_TIMEOUT_MS = 5000;      // a stalled connection hangs, not fails
  const RETRY_MS = 2000;
  const STALE_RACE_MS = 3000;        // network vs. last good copy after a refresh
  const ECHO_WINDOW_MS = 20000;

  // The offline HTML export answers /api from baked data: nothing to do there.
  const supported = !window.__SLIDES_BUNDLE;

  const opts = { loadLib: null, onToggle: null, onGoto: null, persistentBadge: false };
  let enabled = false;
  let ids = [];
  let gen = 0;

  let entries = new Map();   // id -> Promise<entry> (current generation)
  let resolved = new Map();  // id -> entry          (current generation)
  let stale = new Map();     // id -> entry          (previous generations)
  const assets = new Map();  // path -> Promise<blobURL|null>
  const blobs = new Map();   // path -> blobURL (settled)
  const termRuns = new Map(); // "slide:el" -> run JSON | null
  let termUnsub = null;
  const libsDone = new Set();
  const langsDone = new Set();

  const progress = { slides: 0, total: 0, failed: 0, files: 0, filesTotal: 0, skipped: 0, running: false };
  let online = true;

  const bc = ('BroadcastChannel' in window) ? new BroadcastChannel(CHANNEL) : null;

  // ─── Fetching ──────────────────────────────────────────────────────────

  async function fetchOK(url) {
    const r = await fetch(url);
    if (!r.ok) throw new Error(url + ': HTTP ' + r.status);
    return r;
  }

  async function loadEntry(id) {
    const q = encodeURIComponent(id);
    const [slideData, html, thumb] = await Promise.all([
      fetchOK('/api/slide?id=' + q).then(r => r.json()),
      fetchOK('/api/slide/render?id=' + q + '&live=1').then(r => r.text()),
      fetchOK('/api/slide/render?id=' + q).then(r => r.text()),
    ]);
    const a = walk(html, null);
    const b = walk(thumb, null);
    for (const u of b.urls) a.urls.add(u);
    return { id, slideData, html, thumb, urls: a.urls, libs: a.libs, langs: a.langs, terms: a.terms, local: {} };
  }

  function getEntry(id) {
    let p = entries.get(id);
    if (p) return p;
    const my = gen;
    p = loadEntry(id).then(e => {
      if (my === gen) { resolved.set(id, e); stale.delete(id); }
      return e;
    });
    p.catch(() => { if (entries.get(id) === p) entries.delete(id); });
    entries.set(id, p);
    return p;
  }

  function fetchAsset(path) {
    let p = assets.get(path);
    if (p) return p;
    p = (async () => {
      const r = await fetchOK(path);
      const len = parseInt(r.headers.get('content-length') || '0', 10);
      if (len > MAX_ASSET_BYTES) {
        try { if (r.body) r.body.cancel(); } catch {}
        console.warn('offline mode: not caching ' + path + ' (' + Math.round(len / 1048576) + ' MB)');
        progress.skipped++;
        return null;
      }
      return URL.createObjectURL(await r.blob());
    })();
    p.then(u => { if (u) blobs.set(path, u); }, () => { if (assets.get(path) === p) assets.delete(path); });
    assets.set(path, p);
    return p;
  }

  // ─── HTML scanning / rewriting ─────────────────────────────────────────

  function localPath(raw) {
    if (!raw) return null;
    raw = String(raw).trim();
    if (!raw || /^(data|blob|javascript):/i.test(raw) || raw.charAt(0) === '#') return null;
    let u;
    try { u = new URL(raw, location.href); } catch { return null; }
    if (u.origin !== location.origin || !u.pathname.startsWith('/assets/')) return null;
    return u.pathname + u.search;
  }

  const LIB_SELECTORS = {
    mermaid: '.el-mermaid',
    katex: '.el-math, .el-math-inline',
    qrcode: '.el-qrcode',
    chart: '.el-chart',
    take: '.el-take-player',
  };
  const XLINK = 'http://www.w3.org/1999/xlink';

  // walk parses html, collects the /assets/ URLs it references (plus the libs
  // and Prism languages it needs) and, when map is given, replaces every URL
  // found in map. Returns the original string untouched when nothing changed.
  function walk(html, map) {
    const t = document.createElement('template');
    t.innerHTML = html;
    const root = t.content;
    const urls = new Set();
    let changed = false;
    const sub = raw => {
      const p = localPath(raw);
      if (!p) return null;
      urls.add(p);
      const b = map && map.get(p);
      if (b) { changed = true; return b; }
      return null;
    };
    const attr = (sel, name) => root.querySelectorAll(sel).forEach(el => {
      const r = sub(el.getAttribute(name));
      if (r) el.setAttribute(name, r);
    });
    attr('img[src], video[src], audio[src], source[src], track[src], input[src]', 'src');
    attr('video[poster]', 'poster');
    attr('[data-take-src]', 'data-take-src');
    root.querySelectorAll('image').forEach(el => {
      if (el.hasAttribute('href')) {
        const r = sub(el.getAttribute('href'));
        if (r) el.setAttribute('href', r);
      } else if (el.hasAttributeNS(XLINK, 'href')) {
        const r = sub(el.getAttributeNS(XLINK, 'href'));
        if (r) el.setAttributeNS(XLINK, 'xlink:href', r);
      }
    });
    root.querySelectorAll('[srcset]').forEach(el => {
      let hit = false;
      const out = el.getAttribute('srcset').split(',').map(part => {
        const bits = part.trim().split(/\s+/);
        const r = sub(bits[0]);
        if (r) { hit = true; bits[0] = r; }
        return bits.join(' ');
      }).join(', ');
      if (hit) el.setAttribute('srcset', out);
    });
    const css = s => s.replace(/url\(\s*(['"]?)([^'")]+)\1\s*\)/g, (m, q, u) => {
      const r = sub(u);
      return r ? 'url(' + q + r + q + ')' : m;
    });
    root.querySelectorAll('[style]').forEach(el => {
      const s = el.getAttribute('style');
      if (s.indexOf('url(') === -1) return;
      const n = css(s);
      if (n !== s) el.setAttribute('style', n);
    });
    root.querySelectorAll('style').forEach(el => {
      const s = el.textContent;
      if (s.indexOf('url(') === -1) return;
      const n = css(s);
      if (n !== s) el.textContent = n;
    });

    const libs = [];
    const langs = new Set();
    const terms = [];
    if (!map) {
      root.querySelectorAll('.el-terminal-box[data-el-id]').forEach(el => terms.push(el.dataset.elId));
      for (const name in LIB_SELECTORS) {
        if (root.querySelector(LIB_SELECTORS[name])) libs.push(name);
      }
      root.querySelectorAll('[class*="language-"]').forEach(el => {
        el.classList.forEach(c => { if (c.startsWith('language-')) langs.add(c.slice(9)); });
      });
    }
    return { html: changed ? t.innerHTML : html, urls, libs, langs, terms };
  }

  // localized returns the entry's HTML with every downloaded asset swapped
  // for its blob: URL, memoised until another asset lands.
  function localized(e, key) {
    if (!e.urls.size) return e[key];
    let any = false;
    for (const u of e.urls) if (blobs.has(u)) { any = true; break; }
    if (!any) return e[key];
    const memo = e.local[key];
    if (memo && memo.n === blobs.size) return memo.html;
    const html = walk(e[key], blobs).html;
    e.local[key] = { n: blobs.size, html };
    return html;
  }

  // ─── Preparing a slide: libs, grammars, assets ─────────────────────────

  function preloadLibs(e) {
    for (const name of e.libs) {
      if (libsDone.has(name)) continue;
      libsDone.add(name);
      try {
        const p = opts.loadLib && opts.loadLib(name);
        if (p && p.catch) p.catch(() => libsDone.delete(name));
      } catch { libsDone.delete(name); }
    }
    const want = [...e.langs].filter(l => !langsDone.has(l));
    if (want.length && window.Prism && Prism.plugins && Prism.plugins.autoloader) {
      want.forEach(l => langsDone.add(l));
      try { Prism.plugins.autoloader.loadLanguages(want, () => {}, () => {}); } catch {}
    }
  }

  async function fetchTerminal(slideID, elID) {
    const r = await fetchOK('/api/terminal/output?slide=' + encodeURIComponent(slideID) +
      '&el=' + encodeURIComponent(elID));
    termRuns.set(slideID + ':' + elID, await r.json());
  }

  // A run finished somewhere: refresh its output and re-download its slide,
  // whose HTML bakes the output and any files the run wrote.
  function ensureTerminalEvents() {
    if (termUnsub || !window.SharedSSE) return;
    termUnsub = SharedSSE.subscribe('terminal', 'run', ev => {
      if (!enabled) return;
      let p = null;
      try { p = JSON.parse(ev.data); } catch { return; }
      if (!p || !p.slideId || !p.elId) return;
      termRuns.delete(p.slideId + ':' + p.elId);
      fetchTerminal(p.slideId, p.elId).catch(() => {});
      const old = resolved.get(p.slideId);
      if (old) {
        stale.set(p.slideId, old);
        resolved.delete(p.slideId);
        entries.delete(p.slideId);
        getEntry(p.slideId).catch(() => {});
      }
    });
  }

  async function prepare(e, my) {
    preloadLibs(e);
    if (e.terms.length) {
      ensureTerminalEvents();
      // One at a time: parallel bursts of these have tripped proxy limits.
      for (const el of e.terms) {
        try { await fetchTerminal(e.id, el); } catch {}
      }
    }
    const todo = [...e.urls].filter(u => !assets.has(u));
    progress.filesTotal += todo.length;
    badgeProgress();
    await Promise.all(todo.map(u => fetchAsset(u).then(() => {}, () => {
      console.warn('offline mode: failed to cache ' + u);
    }).then(() => {
      if (my !== gen) return;
      progress.files++;
      badgeProgress();
    })));
  }

  function preloadFonts() {
    if (!document.fonts || !document.fonts.forEach) return;
    document.fonts.forEach(f => {
      if (f.status === 'unloaded') f.load().catch(() => {});
    });
  }

  async function pool(tasks, n) {
    let i = 0;
    const worker = async () => {
      while (i < tasks.length) {
        const t = tasks[i++];
        await t();
      }
    };
    await Promise.all(Array.from({ length: Math.min(n, tasks.length) }, worker));
  }

  async function run() {
    const my = ++gen;
    // Keep everything we already have as a fallback: if the connection drops
    // halfway through a refresh, the last good copy still serves.
    for (const [id, e] of resolved) stale.set(id, e);
    entries = new Map();
    resolved = new Map();
    const list = ids.slice();
    Object.assign(progress, {
      slides: 0, total: list.length, failed: 0, files: 0, filesTotal: 0, skipped: 0, running: true,
    });
    badgeProgress();
    await pool(list.map(id => async () => {
      if (my !== gen) return;
      try {
        const e = await getEntry(id);
        if (my !== gen) return;
        await prepare(e, my);
        progress.slides++;
      } catch (err) {
        if (my !== gen) return;
        progress.failed++;
        console.warn('offline mode: slide ' + id + ':', err && err.message || err);
      }
      badgeProgress();
    }), CONCURRENCY);
    if (my !== gen) return;
    progress.running = false;
    badgeProgress();
  }

  // ─── Public: cache access ──────────────────────────────────────────────

  function sync(newIds) {
    ids = (newIds || []).slice();
    if (enabled) run();
  }

  async function getSlide(id) {
    let e;
    const fallback = stale.get(id);
    try {
      if (fallback && !resolved.has(id)) {
        e = await Promise.race([
          getEntry(id),
          new Promise(res => setTimeout(() => res(fallback), STALE_RACE_MS)),
        ]);
      } else {
        e = await getEntry(id);
      }
    } catch (err) {
      if (!fallback) throw err;
      setOnline(false);
      e = fallback;
    }
    return { slideData: e.slideData, html: localized(e, 'html'), thumb: localized(e, 'thumb') };
  }

  // ─── Position sync: send queue, local fan-out, echo filter ─────────────

  const keyOf = s => (s.index | 0) + ':' + (s.step | 0) + ':' + (s.blank ? 1 : 0);
  let recent = [];  // { key, t } — positions this browser produced, oldest first

  function remember(state) {
    const now = Date.now();
    recent = recent.filter(r => now - r.t < ECHO_WINDOW_MS);
    recent.push({ key: keyOf(state), t: now });
  }

  function isEcho(state) {
    if (!enabled || !state) return false;
    const now = Date.now();
    recent = recent.filter(r => now - r.t < ECHO_WINDOW_MS);
    const k = keyOf(state);
    const i = recent.findIndex(r => r.key === k);
    if (i === -1) return false;
    // Everything before it was overtaken on the server too.
    recent.splice(0, i + 1);
    return true;
  }

  let queued = null;   // { state, sender } — latest position not yet accepted
  let sending = false;
  let wake = null;

  function send(state, sender) {
    state = { index: state.index | 0, step: state.step | 0, blank: !!state.blank };
    remember(state);
    if (bc) bc.postMessage({ type: 'goto', state });
    queued = { state, sender };
    if (!sending) pump();
  }

  function pending() { return sending || !!queued; }

  async function pump() {
    sending = true;
    while (queued) {
      const job = queued;
      queued = null;
      let ok = false;
      const ctl = new AbortController();
      const timer = setTimeout(() => ctl.abort(), SEND_TIMEOUT_MS);
      try {
        const r = await job.sender(job.state, ctl.signal);
        // A 5xx is the proxy/tunnel talking: the server itself is unreachable.
        // Anything else is an answer (4xx included), so stop retrying.
        ok = !!r && r.status < 500;
      } catch {}
      clearTimeout(timer);
      if (ok) { setOnline(true); continue; }
      setOnline(false);
      if (!queued) queued = job;   // newer moves overtake the retry
      await new Promise(res => {
        wake = res;
        setTimeout(res, RETRY_MS);
      });
      wake = null;
    }
    sending = false;
  }

  window.addEventListener('online', () => { if (wake) wake(); });
  window.addEventListener('offline', () => { if (enabled) setOnline(false); });

  function setOnline(v) {
    if (v === online) return;
    online = v;
    if (!enabled) return;
    if (!v) badge('⚠ connection lost — slides served from cache', 'warn', opts.persistentBadge);
    else badge('✓ back online — position synced', 'ok', false);
  }

  // ─── Mode toggle + cross-tab sync ──────────────────────────────────────

  function setEnabled(on, broadcast) {
    on = !!on && supported;
    if (on === enabled) return;
    enabled = on;
    try {
      if (on) sessionStorage.setItem(STORE_KEY, '1');
      else sessionStorage.removeItem(STORE_KEY);
    } catch {}
    if (broadcast && bc) bc.postMessage({ type: 'mode', on });
    if (on) {
      online = true;
      preloadFonts();
      if (ids.length) run();
      else badgeProgress();
    } else {
      gen++;
      progress.running = false;
      for (const u of blobs.values()) URL.revokeObjectURL(u);
      blobs.clear();
      assets.clear();
      entries = new Map();
      resolved = new Map();
      stale = new Map();
      termRuns.clear();
      if (termUnsub) { try { termUnsub(); } catch {} termUnsub = null; }
      recent = [];
      badge('offline mode off', 'info', false);
    }
    if (opts.onToggle) { try { opts.onToggle(on); } catch {} }
  }

  if (bc) {
    bc.onmessage = ev => {
      const m = ev.data || {};
      if (m.type === 'mode') setEnabled(m.on, false);
      else if (m.type === 'hello') { if (enabled) bc.postMessage({ type: 'mode', on: true }); }
      else if (m.type === 'goto' && enabled && m.state && opts.onGoto) {
        remember(m.state);
        try { opts.onGoto(m.state); } catch {}
      }
    };
  }

  function init(o) {
    Object.assign(opts, o || {});
    if (!supported) return;
    const h = location.hash.slice(1);
    let want = new URLSearchParams(location.search).has('preload') || h === 'preload';
    if (!want && h) { try { want = new URLSearchParams(h).has('preload'); } catch {} }
    try { if (sessionStorage.getItem(STORE_KEY) === '1') want = true; } catch {}
    if (want) setEnabled(true, true);
    else if (bc) bc.postMessage({ type: 'hello' });
  }

  // ─── Badge ─────────────────────────────────────────────────────────────

  let badgeEl = null;
  let hideTimer = null;
  const TONES = { info: '#9ab', ok: '#7c7', warn: '#fb5', err: '#f77' };

  function badge(text, tone, sticky) {
    if (!badgeEl) {
      badgeEl = document.createElement('div');
      badgeEl.className = 'offline-badge';
      const s = badgeEl.style;
      s.position = 'fixed';
      s.left = '10px';
      s.bottom = '10px';
      s.zIndex = '2147483000';
      s.padding = '4px 10px';
      s.borderRadius = '6px';
      s.background = 'rgba(0,0,0,0.75)';
      s.font = '12px/1.4 system-ui, sans-serif';
      s.pointerEvents = 'none';
      s.transition = 'opacity 0.4s';
      document.body.appendChild(badgeEl);
    }
    badgeEl.textContent = text;
    badgeEl.style.color = TONES[tone] || TONES.info;
    badgeEl.style.opacity = '1';
    clearTimeout(hideTimer);
    if (!sticky) hideTimer = setTimeout(() => { badgeEl.style.opacity = '0'; }, 3500);
  }

  function badgeProgress() {
    if (!enabled) return;
    if (!online) return; // the "connection lost" message wins
    const p = progress;
    if (p.running || !p.total) {
      let t = '⇣ offline mode: ' + p.slides + '/' + p.total + ' slides';
      if (p.filesTotal) t += ', ' + p.files + '/' + p.filesTotal + ' files';
      badge(t, 'info', true);
      return;
    }
    let t = '✓ offline-ready: ' + p.slides + ' slides';
    if (p.filesTotal) t += ', ' + (p.filesTotal - p.skipped) + ' files';
    const problems = [];
    if (p.failed) problems.push(p.failed + ' slides failed');
    if (p.skipped) problems.push(p.skipped + ' large files not cached');
    if (problems.length) t += ' — ' + problems.join(', ');
    badge(t, problems.length ? 'warn' : 'ok', opts.persistentBadge);
  }

  window.SlidesOffline = {
    init,
    active: () => enabled,
    toggle: () => setEnabled(!enabled, true),
    sync,
    getSlide,
    terminal: (slideID, elID) => termRuns.get(slideID + ':' + elID),
    send,
    pending,
    isEcho,
  };
})();
