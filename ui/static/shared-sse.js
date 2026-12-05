// shared-sse.js — one SSE stream per channel per browser, fanned out across
// same-origin tabs via BroadcastChannel.
//
// Why this exists: HTTP/1.1 caps same-origin connections at ~6, and SSE
// streams hold a connection forever. With editor + viewer + presenter open
// in one browser, four channels each, we'd burn 12 slots and starve plain
// fetches (the "viewer freezes when presenter opens" symptom). This module
// elects a single leader tab that owns the EventSource for each channel and
// rebroadcasts events to followers, so N tabs share 1 connection per
// channel instead of holding N each.
//
// Public surface:
//   SharedSSE.subscribe(channel, eventName, listener) -> unsubscribe()
//
//   `channel` is one of: 'slide' | 'deck' | 'terminal' | 'presence'.
//   `eventName` matches the SSE `event:` field (e.g. 'goto', 'deck', 'run',
//   'presence'). `listener` is called with a synthetic { data: string } that
//   mimics the real MessageEvent shape used by EventSource consumers in
//   this codebase, so call sites can swap with minimal change.
//
// Leader election: navigator.locks.request('slides-sse-leader', exclusive)
// — the holder is leader for *all* channels (one tab owns every stream).
// On crash/close the lock auto-releases and a follower promotes. Browsers
// without Web Locks fall back to a localStorage heartbeat with a ~5s
// takeover window.

(function () {
  'use strict';

  if (window.SharedSSE) return;

  // ---- channel registry -------------------------------------------------
  //
  // Each channel = one server SSE endpoint. The URL builder runs on the
  // leader at the moment it opens the EventSource, so query params can be
  // dynamic (e.g. NoAdmin's ?username=).
  // withAuth appends ?token=<bearer> to an SSE URL when one is in
  // sessionStorage. EventSource has no header support, so the server
  // accepts the bearer via query param as a fallback. With viewer-auth
  // off (the default), there's no token and the URL is unchanged — the
  // server's middleware is a pass-through too, so it all keeps working.
  function withAuth(url) {
    let tok = '';
    try { tok = sessionStorage.getItem('slides:authToken') || ''; } catch {}
    if (!tok) return url;
    const sep = url.indexOf('?') === -1 ? '?' : '&';
    return url + sep + 'token=' + encodeURIComponent(tok);
  }

  const CHANNELS = {
    slide:    { url: () => withAuth('/api/slide/events'),    events: ['goto'] },
    deck:     { url: () => withAuth('/api/deck/events'),     events: ['deck'] },
    terminal: { url: () => withAuth('/api/terminal/events'), events: ['begin', 'lines', 'run'] },
    presence: {
      // The leader tab might be a viewer/presenter that never loaded the
      // NoAdmin module from editor.js. Read the persisted no-admin email
      // directly from localStorage so any leader can carry the right
      // ?username= query when the server is in --no-admin mode. (In admin
      // mode the cookie auth is enough and the param is ignored.)
      url: () => {
        let email = '';
        try { email = (localStorage.getItem('slides.email') || '').trim().toLowerCase(); } catch {}
        let base;
        if (!/^\S+@\S+\.\S+$/.test(email)) {
          if (window.NoAdmin && window.NoAdmin.urlWithName) {
            base = window.NoAdmin.urlWithName('/api/presence/events');
          } else {
            base = '/api/presence/events';
          }
        } else {
          base = '/api/presence/events?username=' + encodeURIComponent(email);
        }
        return withAuth(base);
      },
      events: ['presence'],
    },
  };

  const TAB_ID = 't-' + Math.random().toString(36).slice(2, 10) +
                 '-' + Date.now().toString(36);

  // ---- in-tab dispatch --------------------------------------------------
  //
  // listeners[channel][event] = Set<fn>. subscribe() always touches this;
  // both the leader's local SSE-pump and incoming BroadcastChannel messages
  // dispatch through it.
  const listeners = Object.create(null);
  function dispatchLocal(channel, event, data) {
    const ch = listeners[channel];
    if (!ch) return;
    const set = ch[event];
    if (!set) return;
    const ev = { data };
    set.forEach(fn => { try { fn(ev); } catch {} });
  }

  // refCounts[channel] = number of active subscribers in this tab. Drives
  // leader-side EventSource lifecycle: open on first subscriber, close on
  // last. Counted globally too (across tabs) via BroadcastChannel pings,
  // so leader can drop streams nobody listens to.
  const localRefs = Object.create(null);
  const remoteRefs = Object.create(null);    // tabId -> { channel: count }

  function totalRefs(channel) {
    let n = localRefs[channel] || 0;
    for (const t in remoteRefs) n += (remoteRefs[t][channel] || 0);
    return n;
  }

  // ---- BroadcastChannel transport --------------------------------------
  //
  // Messages:
  //   { kind: 'event',   channel, event, data }            leader -> followers
  //   { kind: 'refs',    tabId, refs: {channel: count} }   any -> all (sticky)
  //   { kind: 'bye',     tabId }                            tab close
  //   { kind: 'snap-req', from, channel }                  follower -> leader
  //   { kind: 'snap-rsp', to, channel, items: [{event,data}] }
  //   { kind: 'leader',  tabId }                            leader announces
  const bc = ('BroadcastChannel' in window)
    ? new BroadcastChannel('slides-sse')
    : null;

  let amLeader = false;
  let leaderTabId = null;

  // Leader-only: per-channel snapshot of presence-style state so a tab that
  // joins late doesn't have to wait for the next heartbeat. Keyed by
  // sessionId for presence; other channels don't snapshot.
  const presenceSnapshot = new Map();   // sessionId -> raw data string

  function bcPost(msg) { if (bc) bc.postMessage(msg); }

  function announceRefs() {
    bcPost({ kind: 'refs', tabId: TAB_ID, refs: { ...localRefs } });
  }

  if (bc) {
    bc.addEventListener('message', e => {
      const m = e.data;
      if (!m) return;
      switch (m.kind) {
        case 'event':
          // Followers (and the leader, who already dispatched locally before
          // posting) hear about new SSE events. Skip when it came from us.
          if (m.from === TAB_ID) return;
          dispatchLocal(m.channel, m.event, m.data);
          if (m.channel === 'presence') updatePresenceSnapshot(m.event, m.data);
          break;
        case 'refs':
          if (m.tabId === TAB_ID) return;
          remoteRefs[m.tabId] = m.refs || {};
          if (amLeader) reconcileLeaderStreams();
          break;
        case 'bye':
          delete remoteRefs[m.tabId];
          if (amLeader) reconcileLeaderStreams();
          break;
        case 'snap-req':
          if (!amLeader) return;
          if (m.channel !== 'presence') return;
          const items = [];
          presenceSnapshot.forEach(data => items.push({ event: 'presence', data }));
          bcPost({ kind: 'snap-rsp', to: m.from, channel: m.channel, items });
          break;
        case 'snap-rsp':
          if (m.to !== TAB_ID) return;
          (m.items || []).forEach(it => dispatchLocal(m.channel, it.event, it.data));
          break;
        case 'leader':
          leaderTabId = m.tabId;
          break;
      }
    });
  }

  // updatePresenceSnapshot maintains the leader's late-joiner replay buffer.
  // A presence event payload is { kind: 'update'|'leave', state: { sessionId, ... } }
  // — we key by sessionId, drop on 'leave', overwrite on 'update'.
  function updatePresenceSnapshot(event, data) {
    if (event !== 'presence') return;
    let payload;
    try { payload = JSON.parse(data); } catch { return; }
    if (!payload || !payload.state || !payload.state.sessionId) return;
    if (payload.kind === 'leave') {
      presenceSnapshot.delete(payload.state.sessionId);
    } else {
      presenceSnapshot.set(payload.state.sessionId, data);
    }
  }

  // ---- leader-side SSE lifecycle ---------------------------------------
  //
  // sources[channel] = active EventSource (leader only). reconcile opens
  // sources whose totalRefs > 0 and closes those that hit zero.
  const sources = Object.create(null);

  function openStream(channel) {
    if (sources[channel]) return;
    const cfg = CHANNELS[channel];
    if (!cfg) return;
    let es;
    try { es = new EventSource(cfg.url()); }
    catch { return; }
    sources[channel] = es;
    cfg.events.forEach(eventName => {
      es.addEventListener(eventName, msg => {
        const data = msg.data;
        // Local dispatch first (leader's own subscribers), then fan out.
        dispatchLocal(channel, eventName, data);
        if (channel === 'presence') updatePresenceSnapshot(eventName, data);
        bcPost({ kind: 'event', from: TAB_ID, channel, event: eventName, data });
      });
    });
    // The browser auto-reconnects on a *transient* drop, but a CLOSED state is
    // terminal — it happens when the server returns an error status (e.g. mid
    // restart) or the connect was unauthenticated (token not ready yet). In
    // that case nothing reopens the stream and followers stop getting events
    // (the "admin shows presence, editor doesn't" symptom). Reopen it ourselves
    // with a freshly built URL (which re-reads the current token) after a short
    // backoff, as long as something still wants this channel.
    es.onerror = () => {
      if (es.readyState !== 2 /* EventSource.CLOSED */) return; // transient; let the browser retry
      if (sources[channel] !== es) return;                     // already replaced
      delete sources[channel];
      try { es.close(); } catch {}
      setTimeout(() => {
        if (amLeader && totalRefs(channel) > 0) openStream(channel);
      }, 1500);
    };
  }

  function closeStream(channel) {
    const es = sources[channel];
    if (!es) return;
    try { es.close(); } catch {}
    delete sources[channel];
    if (channel === 'presence') presenceSnapshot.clear();
  }

  function reconcileLeaderStreams() {
    if (!amLeader) return;
    for (const channel in CHANNELS) {
      if (totalRefs(channel) > 0) openStream(channel);
      else closeStream(channel);
    }
  }

  // ---- leader election --------------------------------------------------
  //
  // Web Locks: the request callback resolves only when the lock is held;
  // we hold it for the lifetime of the tab by returning a never-resolving
  // promise. On unload/crash the browser releases the lock and the next
  // waiter promotes.
  function becomeLeader() {
    if (amLeader) return;
    amLeader = true;
    leaderTabId = TAB_ID;
    bcPost({ kind: 'leader', tabId: TAB_ID });
    reconcileLeaderStreams();
  }

  function tryWebLocks() {
    if (!('locks' in navigator) || !navigator.locks || !navigator.locks.request) {
      return false;
    }
    navigator.locks.request('slides-sse-leader', { mode: 'exclusive' }, () => {
      becomeLeader();
      return new Promise(() => { /* hold forever */ });
    }).catch(() => { /* lock aborted; election will retry on next subscribe */ });
    return true;
  }

  // localStorage fallback. Leader writes a heartbeat; followers take over
  // after a stale window. Race resolved by compare-and-swap on tabId.
  const LS_KEY = 'slides.sse.leader';
  const HB_INTERVAL_MS = 2000;
  const STALE_MS = 5000;
  let hbTimer = null;

  function lsRead() {
    try { return JSON.parse(localStorage.getItem(LS_KEY) || 'null'); }
    catch { return null; }
  }
  function lsWrite(v) {
    try { localStorage.setItem(LS_KEY, JSON.stringify(v)); } catch {}
  }
  function lsHeartbeat() {
    if (!amLeader) return;
    lsWrite({ tabId: TAB_ID, ts: Date.now() });
  }
  function lsTryTakeover() {
    const cur = lsRead();
    const now = Date.now();
    if (cur && now - (cur.ts || 0) < STALE_MS) {
      leaderTabId = cur.tabId;
      return false;
    }
    // Stale (or empty). Claim it; verify after a brief jitter to dodge races.
    lsWrite({ tabId: TAB_ID, ts: now });
    setTimeout(() => {
      const after = lsRead();
      if (after && after.tabId === TAB_ID) becomeLeader();
    }, 50 + Math.floor(Math.random() * 100));
    return true;
  }
  function startLsFallback() {
    lsTryTakeover();
    hbTimer = setInterval(() => {
      if (amLeader) lsHeartbeat();
      else lsTryTakeover();
    }, HB_INTERVAL_MS);
  }

  if (!tryWebLocks()) startLsFallback();

  // ---- cleanup ----------------------------------------------------------
  window.addEventListener('pagehide', () => {
    bcPost({ kind: 'bye', tabId: TAB_ID });
    if (hbTimer) clearInterval(hbTimer);
    // Release localStorage leader slot if we held it. Web Locks releases on
    // its own.
    if (amLeader) {
      const cur = lsRead();
      if (cur && cur.tabId === TAB_ID) {
        try { localStorage.removeItem(LS_KEY); } catch {}
      }
    }
    Object.keys(sources).forEach(closeStream);
  });

  // ---- public API -------------------------------------------------------
  function subscribe(channel, eventName, listener) {
    if (!CHANNELS[channel]) {
      throw new Error('SharedSSE: unknown channel ' + channel);
    }
    listeners[channel] = listeners[channel] || Object.create(null);
    listeners[channel][eventName] = listeners[channel][eventName] || new Set();
    listeners[channel][eventName].add(listener);
    localRefs[channel] = (localRefs[channel] || 0) + 1;
    announceRefs();
    if (amLeader) reconcileLeaderStreams();

    // Late-joiner replay: if we're a follower and this is the first local
    // subscriber for `channel`, ask the leader for a snapshot. Currently
    // only meaningful for presence (others don't snapshot server-side).
    if (!amLeader && channel === 'presence' && localRefs[channel] === 1) {
      bcPost({ kind: 'snap-req', from: TAB_ID, channel });
    }

    let active = true;
    return function unsubscribe() {
      if (!active) return;
      active = false;
      const set = listeners[channel] && listeners[channel][eventName];
      if (set) set.delete(listener);
      localRefs[channel] = Math.max(0, (localRefs[channel] || 1) - 1);
      announceRefs();
      if (amLeader) reconcileLeaderStreams();
    };
  }

  window.SharedSSE = { subscribe };
})();
