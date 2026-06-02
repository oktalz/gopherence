// Offline runtime for the exported HTML bundle.
//
// The viewer was written to talk to the live server's API. In a static bundle
// there is no server, so this shim — installed BEFORE the viewer's own scripts
// — answers every /api/ call from the data baked into deck-data.js
// (window.__SLIDES_BUNDLE) and stubs EventSource so SSE doesn't spam retries.
//
// The viewer also monkey-patches window.fetch for auth; because this runs
// first, that wrapper ends up wrapping *this* shim and simply forwards to it.
(function () {
  'use strict';
  var B = window.__SLIDES_BUNDLE || {};

  function jsonResp(obj, status) {
    return new Response(JSON.stringify(obj === undefined ? null : obj), {
      status: status || 200,
      headers: { 'Content-Type': 'application/json' },
    });
  }
  function htmlResp(s) {
    return new Response(s || '', {
      status: 200,
      headers: { 'Content-Type': 'text/html; charset=utf-8' },
    });
  }
  function has(path, seg) { return path.indexOf(seg) !== -1; }

  var orig = (typeof window.fetch === 'function') ? window.fetch.bind(window) : null;

  window.fetch = function (input, init) {
    var url = (typeof input === 'string') ? input : (input && input.url) || '';
    var path = url, qs = '';
    var qi = url.indexOf('?');
    if (qi >= 0) { path = url.slice(0, qi); qs = url.slice(qi + 1); }

    if (!has(path, '/api/')) {
      // Static asset (or anything non-API): hit the real fetch so relative
      // /static and /assets files load from the bundle.
      return orig ? orig(input, init) : Promise.reject(new Error('offline bundle: no fetch'));
    }

    var P;
    try { P = new URLSearchParams(qs); } catch (e) { P = { get: function () { return null; } }; }

    // Order matters: check the more specific /api/slide/* before /api/slide.
    if (has(path, '/api/deck')) return Promise.resolve(jsonResp(B.deck || {}));
    if (has(path, '/api/slides')) return Promise.resolve(jsonResp(B.slides || []));
    if (has(path, '/api/slide/render')) return Promise.resolve(htmlResp((B.render || {})[P.get('id')] || ''));
    if (has(path, '/api/slide/current')) return Promise.resolve(jsonResp({ slide: 0, step: 0, blank: false }));
    if (has(path, '/api/slide')) return Promise.resolve(jsonResp((B.slide || {})[P.get('id')] || {}));
    if (has(path, '/api/passcode/status')) return Promise.resolve(jsonResp({ noAdmin: false }));
    if (has(path, '/api/viewer/status')) return Promise.resolve(jsonResp({ mode: 'off' }));
    if (has(path, '/api/me')) return Promise.resolve(jsonResp({}));
    if (has(path, '/api/terminal/output')) {
      var key = (P.get('slide') || '') + ':' + (P.get('el') || '');
      return Promise.resolve(jsonResp((B.terminal || {})[key] || { lines: [] }));
    }
    // Everything else (presence, goto, runs, code save) is a no-op in a static
    // bundle. Return an empty 200 — never a 401 — so the viewer's auth wrapper
    // does not bounce to /login.
    return Promise.resolve(jsonResp({}));
  };

  // No server → no Server-Sent Events. Stub EventSource so shared-sse.js binds
  // to an inert object instead of retrying a dead connection forever.
  function NoopEventSource() {
    this.readyState = 2; // CLOSED
    this.url = '';
    this.withCredentials = false;
  }
  NoopEventSource.prototype.close = function () {};
  NoopEventSource.prototype.addEventListener = function () {};
  NoopEventSource.prototype.removeEventListener = function () {};
  NoopEventSource.prototype.dispatchEvent = function () { return false; };
  NoopEventSource.CONNECTING = 0;
  NoopEventSource.OPEN = 1;
  NoopEventSource.CLOSED = 2;
  try { window.EventSource = NoopEventSource; } catch (e) { /* frozen — ignore */ }
})();
