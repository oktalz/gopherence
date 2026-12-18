// Terminal recording ("take") elements in the viewer, played by the gotake
// player (github.com/oktalz/go-take, vendored under /static/gotake/).
//
// The server renders each element as a still poster <img> plus an empty
// .el-take-player carrying the options as data attributes. wire() mounts a
// player there; the poster stays underneath until the player has loaded, so
// a missing or unreadable recording (or a file:// export, where fetch is
// blocked) still shows the frame.
//
// The player fills the element box and scales the terminal to fit it
// (fit: 'contain'), so it sits where the poster was.
//
// The terminal uses the deck's embedded Liberation Mono (fonts.css), like
// code and terminal elements, so it is laid out the same on every OS and
// the editor's "fit height to recording" (fitHeight) matches the viewer.
// The font is a lazily loaded web font: xterm measures the character cell
// once, when the terminal opens, so players are only created after it has
// loaded, or the first terminal on a page would be laid out with fallback
// metrics.
//
// The player never keeps focus. Its keyboard shortcuts (space, arrows) would
// collide with slide navigation, and focus in xterm's hidden textarea makes
// the viewer ignore keys altogether. It is driven with the mouse, by
// autoplay, or by the run key (playAll).
window.SlidesTake = (function () {
  // Resolved from this script's own URL so the offline HTML export, which
  // serves static/ relative to the page, finds xterm.js too.
  const BASE = (document.currentScript && document.currentScript.src || '/static/take-render.js')
    .replace(/[^/]*$/, '') + 'gotake/';
  // Playback state of each recording when its slide was left, by element id,
  // so returning to the slide continues where it was (same as audio/video).
  const positions = new Map();
  const FONT_FAMILY = '"Liberation Mono", monospace';
  const FONT_SIZE = 15; // the player's default
  let loading = null;

  function ensurePlayer() {
    if (loading) return loading;
    const script = window.GoTakePlayer ? Promise.resolve() : new Promise((resolve, reject) => {
      const s = document.createElement('script');
      s.src = BASE + 'gotake-player.js';
      s.onload = () => resolve();
      s.onerror = () => reject(new Error('failed to load ' + s.src));
      document.head.appendChild(s);
    });
    const font = document.fonts
      ? document.fonts.load(FONT_SIZE + 'px ' + FONT_FAMILY).catch(() => {})
      : Promise.resolve();
    loading = Promise.all([script, font]);
    loading.catch(() => { loading = null; });
    return loading;
  }

  function options(d) {
    const o = {
      autoplay: false, // started below, after the delay and the saved position
      loop: 'loop' in d,
      controls: d.controls !== 'false',
      fit: 'contain',
      fontFamily: FONT_FAMILY,
      fontSize: FONT_SIZE,
      // no data-poster means the end of the recording, as on the server
      poster: d.poster || Infinity,
      xtermBase: BASE + 'xterm',
    };
    if (d.speed) o.speed = +d.speed;
    if (d.idleTimeLimit) o.idleTimeLimit = +d.idleTimeLimit;
    if (d.startAt) o.startAt = d.startAt;
    if (d.stopAt) o.stopAt = d.stopAt;
    return o;
  }

  function mount(wrap) {
    const host = wrap.querySelector('.el-take-player');
    if (!host || host.__take || !host.dataset.takeSrc) return;
    const d = host.dataset;
    const p = new window.GoTakePlayer.Player(host, options(d));
    host.__take = p;
    host.addEventListener('focusin', e => { if (e.target && e.target.blur) e.target.blur(); });
    p.load(d.takeSrc).then(() => {
      if (host.__take !== p) return; // left the slide while loading
      wrap.classList.add('take-ready');
      const id = wrap.getAttribute('data-el-id');
      const saved = id && positions.get(id);
      if (saved) {
        positions.delete(id);
        p.seek(saved.t);
        if (saved.playing) p.play();
      } else if ('autoplay' in d) {
        const delay = +d.autoplayDelay || 0;
        if (delay > 0) p._takeTimer = setTimeout(() => p.play(), delay);
        else p.play();
      }
    }).catch(err => {
      // keep the server-rendered poster instead of the player's error box
      console.warn('take:', err && err.message || err);
      if (host.__take === p) host.__take = null;
      host.innerHTML = '';
    });
  }

  function dispose(host) {
    const p = host.__take;
    if (!p) return;
    host.__take = null;
    clearTimeout(p._takeTimer);
    if (p.term) p.dispose();
  }

  // wire mounts a player on every recording under root.
  function wire(root) {
    if (!root || !root.querySelector('.el-take-player[data-take-src]')) return Promise.resolve();
    return ensurePlayer().then(() => {
      root.querySelectorAll('.el-take').forEach(mount);
    }).catch(err => console.warn('take:', err.message));
  }

  // capture remembers where each recording under root is and stops it. Call
  // it on the outgoing slide before its DOM is dropped: a detached player
  // would keep its animation frame loop running.
  function capture(root) {
    if (!root) return;
    root.querySelectorAll('.el-take').forEach(wrap => {
      const host = wrap.querySelector('.el-take-player');
      const p = host && host.__take;
      if (!p) return;
      const id = wrap.getAttribute('data-el-id');
      if (id && p.term) positions.set(id, { t: p.time, playing: p.playing });
      dispose(host);
    });
  }

  // playAll restarts every recording under root from its start point (the
  // run key; mirrors audio/video restarting from 0).
  function playAll(root) {
    if (!root) return;
    root.querySelectorAll('.el-take-player').forEach(host => {
      const p = host.__take;
      if (!p || !p.term) return;
      clearTimeout(p._takeTimer);
      p.pause();
      p.seek(p.startTime());
      p.play();
    });
  }

  // fitHeight returns the element height at which the player, at width w,
  // shows recording c (src: its URL) with no empty bands around the
  // terminal. It loads the player off-screen and measures it: the terminal's
  // size comes from the font, and the player adds padding and a control
  // bar. With fit: 'contain' the terminal is scaled into the viewport minus
  // its padding, so the matching height is
  // bar + vertical padding + (w - horizontal padding) * screenH / screenW.
  async function fitHeight(c, w, src) {
    await ensurePlayer();
    const host = document.createElement('div');
    host.style.cssText = 'position:fixed;left:-20000px;top:0;width:10000px;visibility:hidden;pointer-events:none';
    document.body.appendChild(host);
    const p = new window.GoTakePlayer.Player(host, {
      fit: 'none', controls: !c.hideControls, poster: 0,
      fontFamily: FONT_FAMILY, fontSize: FONT_SIZE, xtermBase: BASE + 'xterm',
    });
    try {
      await p.load(src);
      // let xterm lay out the terminal at the recording's size
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const screen = host.querySelector('.xterm-screen');
      const vp = getComputedStyle(host.querySelector('.gotake-viewport'));
      const bar = host.querySelector('.gotake-bar');
      const sw = screen && screen.offsetWidth, sh = screen && screen.offsetHeight;
      if (!sw || !sh) throw new Error('cannot measure the terminal');
      const padX = parseFloat(vp.paddingLeft) + parseFloat(vp.paddingRight);
      const padY = parseFloat(vp.paddingTop) + parseFloat(vp.paddingBottom);
      const barH = bar ? bar.offsetHeight : 0;
      return Math.round(barH + padY + (w - padX) * sh / sw);
    } finally {
      if (p.term) p.dispose();
      host.remove();
    }
  }

  // preload fetches the player ahead of the first recording (offline mode).
  return { wire, capture, playAll, fitHeight, preload: ensurePlayer };
})();
