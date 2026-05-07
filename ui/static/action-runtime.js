// Element-action playback runtime.
//
// A "runtime" instance is bound to one scaler/canvas element and owns the
// per-element state for that scope. The viewer creates a runtime against the
// active stage scaler and plays forward animations; the presenter creates a
// runtime against its preview scaler and only ever calls applyStepsInstant
// to mirror the audience's resting state.
//
// This module was extracted from viewer.html to share the state-folding
// logic between the two windows. The viewer was the original author of every
// function here — when you change behaviour, change it here, never copy.
//
// Exported as Slides.actions.create(scalerEl) -> Runtime.

(function (global) {
  // ── Pure helpers (no DOM, no state) ──────────────────────────────────────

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

  function parseActions(node) {
    const raw = node.dataset.actions;
    if (!raw) return [];
    try { return JSON.parse(raw); } catch { return []; }
  }

  function readBaseProps(node) {
    const cs = node.style;
    return {
      left:       cs.left,
      top:        cs.top,
      width:      cs.width,
      height:     cs.height,
      transform:  parseTransform(cs.transform),
      opacity:    cs.opacity || '1',
      color:      cs.color   || '',
      background: cs.background || cs.backgroundColor || '',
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
    if (set('background') && props.background !== undefined && props.background !== '') node.style.background = props.background;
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
    const elActions = new Map(); // elID -> Action[]
    const elState   = new Map(); // elID -> { actionIdx, props }
    const stepQueue = [];        // cluster[] in click-step order
    const state = { stepIndex: 0 };

    function find(elID) {
      return scaler.querySelector(`[data-el-id="${CSS.escape(elID)}"]`);
    }

    function build() {
      elActions.clear();
      elState.clear();
      stepQueue.length = 0;
      state.stepIndex = 0;

      const nodes = scaler.querySelectorAll('[data-actions]');
      nodes.forEach(node => {
        const id = node.dataset.elId;
        if (!id) return;
        const actions = parseActions(node);
        if (!actions.length) return;
        elActions.set(id, actions);
        elState.set(id, { actionIdx: 0, props: readBaseProps(node) });
        const first = actions[0];
        if (first.trigger === 'click' && !first.to) {
          node.style.visibility = 'hidden';
        }
      });

      nodes.forEach(node => {
        const id = node.dataset.elId;
        const actions = elActions.get(id) || [];
        let i = 0;
        while (i < actions.length) {
          if (actions[i].trigger === 'click') {
            const cluster = [{ elID: id, actionIdx: i }];
            let j = i + 1;
            while (j < actions.length && (actions[j].trigger === 'after-previous' || actions[j].trigger === 'with-previous')) {
              cluster.push({ elID: id, actionIdx: j });
              j++;
            }
            stepQueue.push(cluster);
            i = j;
          } else {
            i++;
          }
        }
      });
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
      if (dur === 0) {
        if (delay > 0) {
          return new Promise(resolve => setTimeout(() => { writeProps(node, toProps, changedKeys); resolve(); }, delay));
        }
        writeProps(node, toProps, changedKeys);
        return Promise.resolve();
      }
      return new Promise(resolve => {
        const anim = node.animate([from, to], { duration: dur, delay, easing: ease, fill: 'forwards' });
        let done = false;
        const finish = () => {
          if (done) return;
          done = true;
          writeProps(node, toProps, changedKeys);
          try { anim.cancel(); } catch {}
          resolve();
        };
        anim.onfinish = finish;
        setTimeout(finish, dur + delay + 100);
      });
    }

    function playAction(node, elID, action, opts = {}) {
      const st = elState.get(elID) || { actionIdx: 0, props: readBaseProps(node) };
      const fromProps = st.props;
      if (action.type === 'wait') {
        st.actionIdx++;
        elState.set(elID, st);
        if (opts.instant) return Promise.resolve();
        const ms = (action.duration || 0) + (action.delay || 0);
        return new Promise(resolve => setTimeout(resolve, ms));
      }
      if (action.to) {
        const toProps = applyTo(fromProps, action.to);
        adjustRotateForDirection(fromProps, toProps, action);
        st.actionIdx++;
        st.props = toProps;
        elState.set(elID, st);
        const p = opts.instant
          ? Promise.resolve().then(() => writeProps(node, toProps))
          : playPropertyDelta(node, fromProps, toProps, action);
        return p;
      }
      if (opts.instant) {
        node.style.visibility = '';
        st.actionIdx++;
        elState.set(elID, st);
        return Promise.resolve();
      }
      return playCanned(node, action).then(() => {
        st.actionIdx++;
        elState.set(elID, st);
      });
    }

    async function playCluster(cluster, opts = {}) {
      let parallel = [];
      for (const item of cluster) {
        const node = find(item.elID);
        if (!node) continue;
        const actions = elActions.get(item.elID) || [];
        const action = actions[item.actionIdx];
        if (!action) continue;
        if (action.trigger === 'with-previous' && parallel.length) {
          parallel.push(playAction(node, item.elID, action, opts));
        } else {
          if (parallel.length) await Promise.all(parallel);
          parallel = [playAction(node, item.elID, action, opts)];
        }
      }
      if (parallel.length) await Promise.all(parallel);
    }

    function playAutoActions() {
      for (const [elID, actions] of elActions) {
        const node = find(elID);
        if (!node) continue;
        const autoChain = [];
        let i = 0;
        while (i < actions.length) {
          if (actions[i].trigger === 'auto') {
            autoChain.push({ elID, actionIdx: i });
            let j = i + 1;
            while (j < actions.length && (actions[j].trigger === 'after-previous' || actions[j].trigger === 'with-previous')) {
              autoChain.push({ elID, actionIdx: j });
              j++;
            }
            i = j;
          } else {
            i++;
          }
        }
        if (autoChain.length) playCluster(autoChain);
      }
    }

    function applyStepsInstant(targetStep) {
      const limit = targetStep === 'all' ? stepQueue.length : targetStep;
      for (const [elID] of elActions) {
        const node = find(elID);
        if (!node) continue;
        node.classList.remove(...[...node.classList].filter(c => c.startsWith('anim-')));
        const baseProps = (elState.get(elID) || {}).props;
        if (baseProps) writeProps(node, baseProps);
        elState.set(elID, { actionIdx: 0, props: baseProps });
        const acts = elActions.get(elID) || [];
        if (acts[0] && acts[0].trigger === 'click' && !acts[0].to) {
          node.style.visibility = 'hidden';
        } else {
          node.style.visibility = '';
        }
      }
      for (let i = 0; i < limit && i < stepQueue.length; i++) {
        const cluster = stepQueue[i];
        for (const item of cluster) {
          const node = find(item.elID);
          if (!node) continue;
          const action = (elActions.get(item.elID) || [])[item.actionIdx];
          if (!action) continue;
          if (action.to) {
            const st = elState.get(item.elID);
            const toProps = applyTo(st.props, action.to);
            adjustRotateForDirection(st.props, toProps, action);
            writeProps(node, toProps);
            st.actionIdx = item.actionIdx + 1;
            st.props = toProps;
          } else {
            node.style.visibility = '';
            const st = elState.get(item.elID);
            st.actionIdx = item.actionIdx + 1;
          }
        }
      }
      state.stepIndex = Math.min(limit, stepQueue.length);
    }

    return {
      build,
      playCluster,
      playAutoActions,
      applyStepsInstant,
      get stepCount() { return stepQueue.length; },
      get stepIndex() { return state.stepIndex; },
      set stepIndex(v) { state.stepIndex = v; },
      // For viewer's existing call sites that increment then play.
      stepCluster(idx) { return stepQueue[idx]; },
    };
  }

  global.Slides = global.Slides || {};
  global.Slides.actions = { create: createRuntime };
})(window);
