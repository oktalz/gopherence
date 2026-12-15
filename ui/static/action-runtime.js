// Slide-action playback runtime.
//
// A "runtime" instance is bound to one scaler/canvas element and owns the
// per-target state for the slide currently rendered into it. The viewer
// creates a runtime against the active stage scaler and plays forward
// animations; the presenter creates a runtime against its preview scaler
// and only ever calls applyStepsInstant to mirror the audience's resting
// state.
//
// On-DOM contract: the slide's <div class="slide-canvas"> carries
// `data-slide-actions` — a JSON array of slide actions. Each action is
//   { target, trigger, duration, delay?, easing?, type?, direction?, loop?, to? }
// where `target` is the ID of the element on the slide. The runtime resolves
// targets via [data-el-id="..."] inside the scaler.
//
// "init" trigger entries are NOT in this stream: the Go renderer collapses
// them into the elements' base state before emitting HTML, so the runtime
// only ever sees auto / click / after-previous / with-previous entries.
//
// `data-actions-loop` on the same canvas turns on loop mode: the auto
// timeline (every auto chain) restarts from the base state each time it
// finishes. The first click step is a synthetic "stop loop" step, so an
// advance (local or a presenter's remote goto) stops the loop: the pass in
// flight plays to its end and stays there. Leaving the slide (destroy, or the
// canvas leaving the DOM) stops it too.
//
// after-previous / with-previous look back to the immediately preceding
// action in slide.Actions order — NOT to the previous action for the same
// target. This is the slide-level semantics.
//
// Exported as Slides.actions.create(scalerEl) -> Runtime.

(function (global) {
  // ── Pure helpers (no DOM, no state) ──────────────────────────────────────

  // Canned types that bring an element in; keep in step with timeline.js ENTER.
  const ENTRANCES = new Set(['fade-in', 'fly-in', 'zoom-in', 'wipe']);

  function parseTransform(s) {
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

  function transformToString(t) {
    return `rotate(${t.rotate}deg) scale(${t.sx},${t.sy}) skew(${t.skx}deg,${t.sky}deg)`;
  }

  function adjustRotateForDirection(fromProps, toProps, action) {
    if (!action || !action.to || !action.to.transform) return;
    if (typeof action.to.transform.rotate !== 'number') return;
    const r0 = fromProps.transform.rotate;
    const r1 = toProps.transform.rotate;
    const cwDelta = ((r1 - r0) % 360 + 360) % 360;
    const ccwDelta = cwDelta === 0 ? 0 : cwDelta - 360;
    const dir = action.direction || 'shortest';
    let delta;
    if (dir === 'cw')        delta = cwDelta === 0 ? 360 : cwDelta;
    else if (dir === 'ccw')  delta = cwDelta === 0 ? -360 : ccwDelta;
    else                     delta = (cwDelta <= 180) ? cwDelta : ccwDelta;
    toProps.transform.rotate = r0 + delta;
  }

  // shapeFill returns the SVG shape whose fill a "background" action paints,
  // or null when the element isn't a fillable shape (a line, an image-filled
  // shape, any other element: those keep using the box background).
  function shapeFill(node) {
    if (!node.classList.contains('el-shape')) return null;
    const s = node.querySelector(':scope > svg > :is(rect, ellipse, polygon, path)');
    if (!s || (s.getAttribute('fill') || '').startsWith('url(')) return null;
    return s;
  }

  function readBaseProps(node) {
    const cs = node.style;
    const sf = shapeFill(node);
    return {
      left:       cs.left,
      top:        cs.top,
      width:      cs.width,
      height:     cs.height,
      transform:  parseTransform(cs.transform),
      opacity:    cs.opacity || '1',
      color:      cs.color   || '',
      background: sf ? (cs.getPropertyValue('--shape-fill').trim() || sf.getAttribute('fill') || '')
                     : (cs.background || cs.backgroundColor || ''),
    };
  }

  function applyTo(prev, to) {
    const next = { ...prev, transform: { ...prev.transform } };
    if (!to) return next;
    if (to.position) {
      if (typeof to.position.x === 'number') next.left = to.position.x + 'px';
      if (typeof to.position.y === 'number') next.top  = to.position.y + 'px';
    }
    if (to.size) {
      if (typeof to.size.w === 'number') next.width  = to.size.w + 'px';
      if (typeof to.size.h === 'number') next.height = to.size.h + 'px';
    }
    if (to.transform) {
      const t = to.transform;
      if (typeof t.rotate === 'number') next.transform.rotate = t.rotate;
      if (t.scale) {
        if (typeof t.scale.x === 'number' && t.scale.x !== 0) next.transform.sx = t.scale.x;
        if (typeof t.scale.y === 'number' && t.scale.y !== 0) next.transform.sy = t.scale.y;
      }
      if (t.skew) {
        if (typeof t.skew.x === 'number' && t.skew.x !== 0) next.transform.skx = t.skew.x;
        if (typeof t.skew.y === 'number' && t.skew.y !== 0) next.transform.sky = t.skew.y;
      }
    }
    if (typeof to.opacity === 'number') next.opacity = String(to.opacity);
    if (to.color)      next.color      = to.color;
    if (to.background) next.background = to.background;
    return next;
  }

  function writeProps(node, props, keys) {
    const want = keys ? new Set(keys) : null;
    const set = k => !want || want.has(k);
    if (set('left')   && props.left   !== undefined) node.style.left   = props.left;
    if (set('top')    && props.top    !== undefined) node.style.top    = props.top;
    if (set('width')  && props.width  !== undefined) node.style.width  = props.width;
    if (set('height') && props.height !== undefined) node.style.height = props.height;
    if (set('transform') && props.transform !== undefined) {
      node.style.transform = transformToString(props.transform);
    }
    if (set('opacity') && props.opacity !== undefined) node.style.opacity = props.opacity;
    if (set('color') && props.color !== undefined && props.color !== '') node.style.color = props.color;
    if (set('background') && props.background !== undefined && props.background !== '') {
      if (shapeFill(node)) {
        node.classList.add('shape-fill-var');
        node.style.setProperty('--shape-fill', props.background);
      } else {
        node.style.background = props.background;
      }
    }
  }

  function diffProps(from, to) {
    const keys = ['left', 'top', 'width', 'height', 'transform', 'opacity', 'color', 'background'];
    const f = {}, t = {};
    const changed = [];
    for (const k of keys) {
      let a = from[k], b = to[k];
      if (k === 'transform') {
        a = transformToString(a || { rotate: 0, sx: 1, sy: 1, skx: 0, sky: 0 });
        b = transformToString(b || { rotate: 0, sx: 1, sy: 1, skx: 0, sky: 0 });
      }
      if (a !== b) { f[k] = a; t[k] = b; changed.push(k); }
    }
    return changed.length ? [f, t, changed] : null;
  }

  // ── Runtime ──────────────────────────────────────────────────────────────

  function createRuntime(scaler) {
    // actions: full slide.Actions list (init entries already collapsed by the
    //   Go renderer, so we never see Trigger="init" here).
    // tgtState: targetID -> { props } — current animated props per target. Used
    //   so an action's "from" is the post-previous-action state for that
    //   target, not the DOM's current style (which may have been written by an
    //   earlier same-cluster action that hasn't finished yet).
    let actions = [];
    const tgtState = new Map();
    const stepQueue = [];        // cluster[] in click-step order; cluster = { actionIdx }[]
    const state = { stepIndex: 0 };

    // Loop mode (see header). gen is bumped by resetToBase so animations still
    // in flight from before a reset neither write their end state nor chain
    // into their next action. loopToken is bumped to stop the loop.
    let loopMode = false;
    let canvasEl = null;
    let gen = 0;
    let loopToken = 0;
    let loopRunning = false;
    const baseSnap = new Map(); // node -> { style, fillVar } as rendered

    function find(targetID) {
      if (!targetID) return null;
      return scaler.querySelector(`[data-el-id="${CSS.escape(targetID)}"]`);
    }

    // The data-slide-actions blob lives on the .slide-canvas. The scaler may
    // either be that canvas itself or its parent (the viewer wraps it). Look
    // on the scaler first, then fall back to a descendant search.
    function readSlideActions() {
      let raw = scaler.dataset && scaler.dataset.slideActions;
      if (!raw) {
        const canvas = scaler.querySelector('[data-slide-actions]');
        if (canvas) raw = canvas.dataset.slideActions;
      }
      if (!raw) return [];
      try { return JSON.parse(raw); } catch { return []; }
    }

    // Seed tgtState from the DOM for every target referenced by any action.
    // Hide elements whose first non-init action (declaration order) is a
    // canned entrance, whatever its trigger: they appear when it plays.
    function seedTargets() {
      tgtState.clear();
      // Track the first action index per target so we can decide whether to
      // hide the element on initial paint.
      const firstActionByTarget = new Map();
      for (let i = 0; i < actions.length; i++) {
        const a = actions[i];
        if (!a || !a.target) continue;
        if (a.trigger !== 'init' && !firstActionByTarget.has(a.target)) firstActionByTarget.set(a.target, i);
        if (!tgtState.has(a.target)) {
          const node = find(a.target);
          if (node) tgtState.set(a.target, { props: readBaseProps(node) });
        }
      }
      for (const [target, idx] of firstActionByTarget) {
        const a = actions[idx];
        const node = find(target);
        if (!node) continue;
        // Any trigger: an entrance that runs with or after a click, or on
        // load, must not show the element before it plays. Same rule as the
        // editor timeline (timeline.js fold / ENTER).
        if (!a.to && ENTRANCES.has(a.type || 'fade-in')) {
          node.style.visibility = 'hidden';
        }
      }
    }

    function build() {
      actions = readSlideActions();
      stepQueue.length = 0;
      state.stepIndex = 0;
      canvasEl = scaler.matches('[data-slide-actions]') ? scaler : scaler.querySelector('[data-slide-actions]');
      loopMode = !!(canvasEl && canvasEl.dataset.actionsLoop) && autoChains().length > 0;
      snapshotBase();
      seedTargets();
      if (loopMode) stepQueue.push([{ stopLoop: true }]);

      // Cluster the click triggers. A click cluster starts at every action
      // with trigger=="click"; subsequent actions with after-previous /
      // with-previous join it (slide-order, not per-target).
      let i = 0;
      while (i < actions.length) {
        const a = actions[i];
        if (a && a.trigger === 'click') {
          const cluster = [{ actionIdx: i }];
          let j = i + 1;
          while (j < actions.length) {
            const aj = actions[j];
            if (aj && (aj.trigger === 'after-previous' || aj.trigger === 'with-previous')) {
              cluster.push({ actionIdx: j });
              j++;
            } else {
              break;
            }
          }
          stepQueue.push(cluster);
          i = j;
        } else {
          i++;
        }
      }
    }

    function playCanned(node, action) {
      const type      = action.type      || 'fade-in';
      const durMs     = action.duration ?? 500;
      const dur       = durMs + 'ms';
      const delay     = (action.delay    || 0)   + 'ms';
      const ease      = action.easing    || 'ease';
      const direction = action.direction || 'left';
      node.style.visibility = '';
      node.style.setProperty('--anim-dur',   dur);
      node.style.setProperty('--anim-delay', delay);
      node.style.setProperty('--anim-ease',  ease);
      if (action.loop) node.style.setProperty('--anim-iter', 'infinite');
      else             node.style.removeProperty('--anim-iter');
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
      return new Promise(resolve => {
        let done = false;
        const finish = () => { if (done) return; done = true; resolve(); };
        node.addEventListener('animationend', finish, { once: true });
        setTimeout(finish, durMs + (action.delay || 0) + 100);
      });
    }

    function playPropertyDelta(node, fromProps, toProps, action) {
      const diff = diffProps(fromProps, toProps);
      if (!diff) return Promise.resolve();
      const [from, to, changedKeys] = diff;
      const dur   = action.duration ?? 500;
      const delay = action.delay    || 0;
      const ease  = action.easing   || 'ease';
      const g = gen;
      if (dur === 0) {
        if (delay > 0) {
          return new Promise(resolve => setTimeout(() => { if (g === gen) writeProps(node, toProps, changedKeys); resolve(); }, delay));
        }
        writeProps(node, toProps, changedKeys);
        return Promise.resolve();
      }
      return new Promise(resolve => {
        // Shapes animate their fill through --shape-fill (see animations.css).
        if ('background' in from && shapeFill(node)) {
          node.classList.add('shape-fill-var');
          from['--shape-fill'] = from.background; delete from.background;
          to['--shape-fill'] = to.background; delete to.background;
        }
        const anim = node.animate([from, to], { duration: dur, delay, easing: ease, fill: 'forwards' });
        let done = false;
        const finish = () => {
          if (done) return;
          done = true;
          if (g === gen) writeProps(node, toProps, changedKeys);
          try { anim.cancel(); } catch {}
          resolve();
        };
        anim.onfinish = finish;
        setTimeout(finish, dur + delay + 100);
      });
    }

    function playAction(action, opts = {}) {
      // wait: timeline pause that doesn't touch any element. Honour delay+dur.
      if (action.type === 'wait') {
        if (opts.instant) return Promise.resolve();
        const ms = (action.duration || 0) + (action.delay || 0);
        return new Promise(resolve => setTimeout(resolve, ms));
      }
      const node = find(action.target);
      if (!node) return Promise.resolve();
      const st = tgtState.get(action.target) || { props: readBaseProps(node) };
      tgtState.set(action.target, st);
      const fromProps = st.props;

      if (action.to) {
        const toProps = applyTo(fromProps, action.to);
        adjustRotateForDirection(fromProps, toProps, action);
        st.props = toProps;
        if (opts.instant) {
          writeProps(node, toProps);
          return Promise.resolve();
        }
        return playPropertyDelta(node, fromProps, toProps, action);
      }

      if (opts.instant) {
        node.style.visibility = '';
        return Promise.resolve();
      }
      return playCanned(node, action);
    }

    async function playCluster(cluster, opts = {}) {
      // Within a cluster: with-previous siblings run in parallel with the
      // immediately preceding cluster member; after-previous runs once the
      // current parallel batch completes.
      const g = gen;
      let parallel = [];
      for (const item of cluster) {
        if (item.stopLoop) { stopLoop(); continue; }
        const a = actions[item.actionIdx];
        if (!a) continue;
        if (g !== gen) return; // reset to base mid-cluster (loop restart)
        if (a.trigger === 'with-previous' && parallel.length) {
          parallel.push(playAction(a, opts));
        } else {
          if (parallel.length) await Promise.all(parallel);
          if (g !== gen) return;
          parallel = [playAction(a, opts)];
        }
      }
      if (parallel.length) await Promise.all(parallel);
    }

    // Auto chains in slide order: each auto trigger seeds a chain; subsequent
    // after-previous/with-previous join it. Chains play in parallel.
    function autoChains() {
      const chains = [];
      let i = 0;
      while (i < actions.length) {
        const a = actions[i];
        if (a && a.trigger === 'auto') {
          const chain = [{ actionIdx: i }];
          let j = i + 1;
          while (j < actions.length) {
            const aj = actions[j];
            if (aj && (aj.trigger === 'after-previous' || aj.trigger === 'with-previous')) {
              chain.push({ actionIdx: j });
              j++;
            } else {
              break;
            }
          }
          chains.push(chain);
          i = j;
        } else {
          i++;
        }
      }
      return chains;
    }

    function playAutoActions() {
      if (loopMode) {
        // Past the stop-loop step the autos were already applied (instantly)
        // by applyStepsInstant; only the resting slide loops.
        if (state.stepIndex === 0 && !loopRunning) startLoop();
        return;
      }
      for (const chain of autoChains()) playCluster(chain);
    }

    // Remember every action target's inline style as rendered, so a loop pass
    // can restart from the true base state (the DOM is mutated as it plays).
    function snapshotBase() {
      baseSnap.clear();
      for (const a of actions) {
        const node = a && find(a.target);
        if (node && !baseSnap.has(node)) {
          baseSnap.set(node, { style: node.getAttribute('style'), fillVar: node.classList.contains('shape-fill-var') });
        }
      }
    }

    function resetToBase() {
      gen++;
      for (const [node, snap] of baseSnap) {
        for (const an of node.getAnimations()) { try { an.cancel(); } catch {} }
        node.classList.remove(...[...node.classList].filter(c => c.startsWith('anim-')));
        node.classList.toggle('shape-fill-var', snap.fillVar);
        if (snap.style === null) node.removeAttribute('style');
        else node.setAttribute('style', snap.style);
      }
      seedTargets();
    }

    function alive() { return !!(canvasEl && canvasEl.isConnected); }

    function startLoop() {
      const tok = ++loopToken;
      loopRunning = true;
      const chains = autoChains();
      (async () => {
        while (tok === loopToken && alive()) {
          const t0 = performance.now();
          await Promise.all(chains.map(c => playCluster(c)));
          // Floor on a pass so an all-instant timeline can't spin the CPU.
          const left = 300 - (performance.now() - t0);
          if (left > 0) await new Promise(r => setTimeout(r, left));
          if (tok !== loopToken || !alive()) break;
          resetToBase();
          // Let the base state paint before the next pass starts.
          await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
        }
        if (tok === loopToken) loopRunning = false;
      })();
    }

    // Stop looping. The pass in flight runs to its end and stays there.
    function stopLoop() {
      loopToken++;
      loopRunning = false;
    }

    // Apply one action's end state without animating.
    function applyInstant(a) {
      // wait has no visible effect when applied instantly.
      if (!a || a.type === 'wait') return;
      const node = find(a.target);
      if (!node) return;
      const st = tgtState.get(a.target) || { props: readBaseProps(node) };
      tgtState.set(a.target, st);
      if (a.to) {
        const toProps = applyTo(st.props, a.to);
        adjustRotateForDirection(st.props, toProps, a);
        writeProps(node, toProps);
        st.props = toProps;
        return;
      }
      // Canned entrance/exit — collapse to "shown" / "hidden" final state.
      node.style.visibility = '';
      if (a.type === 'fade-out' || a.type === 'zoom-out') node.style.opacity = '0';
    }

    // Reset every target known to us back to its DOM-base state, then replay
    // up to (but not including) targetStep clusters instantly. Used when the
    // viewer rewinds, or the presenter mirrors the audience to a specific
    // step without animation.
    function applyStepsInstant(targetStep) {
      const limit = targetStep === 'all' ? stepQueue.length : targetStep;

      if (loopMode) {
        stopLoop();
        resetToBase();
        state.stepIndex = 0;
        if (limit === 0) { startLoop(); return; }
      } else {
        // Reset DOM to the base state for every target we know about.
        for (const target of tgtState.keys()) {
          const node = find(target);
          if (!node) continue;
          node.classList.remove(...[...node.classList].filter(c => c.startsWith('anim-')));
        }
        // Re-seed: this resets tgtState back to the DOM base + reapplies the
        // initial-hide rule for click-canned-entrance targets.
        seedTargets();
      }

      // Walk from start up to limit and apply each step's actions instantly.
      for (let s = 0; s < limit && s < stepQueue.length; s++) {
        for (const item of stepQueue[s]) {
          if (item.stopLoop) {
            // Loop stopped: the auto timeline rests at its end state.
            for (const chain of autoChains()) for (const it of chain) applyInstant(actions[it.actionIdx]);
            continue;
          }
          applyInstant(actions[item.actionIdx]);
        }
      }
      state.stepIndex = Math.min(limit, stepQueue.length);
    }

    return {
      build,
      // Stop the loop for good (slide torn down / runtime replaced).
      destroy() { stopLoop(); gen++; },
      playCluster,
      playAutoActions,
      applyStepsInstant,
      get stepCount() { return stepQueue.length; },
      get stepIndex() { return state.stepIndex; },
      set stepIndex(v) { state.stepIndex = v; },
      stepCluster(idx) { return stepQueue[idx]; },
    };
  }

  global.Slides = global.Slides || {};
  global.Slides.actions = { create: createRuntime };
})(window);
