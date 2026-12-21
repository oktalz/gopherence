// Viewer-auth shim: when the deck has viewer-auth enabled, attach the
// session token to every same-origin /api/ fetch and redirect to /login
// on 401. With viewer-auth off this is a no-op pass-through, so the
// pre-feature behavior (anonymous viewer) is preserved.
//
// Why monkey-patch fetch instead of editing every call site: viewer.html
// has dozens of plain fetch() calls scattered across slide/asset/event
// flows. Wrapping at the window.fetch boundary attaches auth uniformly
// and survives any future call sites without remembering to swap them.
//
// Why not SlidesAuth.authedFetch directly: that path pops the editor
// passcode modal on 401, which is wrong for an audience viewer — a 401
// here means "the deck operator wants you to log in" and a full page
// bounce to /login is the right UX, not an inline modal.
//
// This file is loaded inside the viewer JS bundle, right after auth.js and
// before shared-sse.js, preserving the original inline-script ordering.
(function () {
  const orig = window.fetch.bind(window);
  window.fetch = function (input, init) {
    init = init || {};
    const url = (typeof input === 'string') ? input
              : (input && input.url) ? input.url : '';
    const sameOrigin = url.startsWith('/') || url.startsWith(location.origin);
    if (!sameOrigin || url.indexOf('/api/') === -1) return orig(input, init);
    const baseHeaders = init.headers || (typeof input !== 'string' ? input.headers : undefined);
    const headers = new Headers(baseHeaders || {});
    const tok = sessionStorage.getItem('slides:authToken');
    if (tok && !headers.has('Authorization')) headers.set('Authorization', 'Bearer ' + tok);
    const method = (init.method
                 || (typeof input !== 'string' ? input.method : 'GET')
                 || 'GET').toUpperCase();
    if (method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS') {
      const csrf = sessionStorage.getItem('slides:authCsrf');
      if (csrf && !headers.has('X-CSRF-Token')) headers.set('X-CSRF-Token', csrf);
    }
    init = { ...init, headers, credentials: init.credentials || 'same-origin' };
    return orig(input, init).then(resp => {
      // 401 handling has two cases we must keep separate:
      //
      //   - Essential endpoints (e.g. /api/deck, /api/slide*): the viewer
      //     can't function without these. A 401 here means the page is
      //     stuck and we should redirect to /login.
      //   - Optional endpoints (/api/presence/*): these can fail silently
      //     when the visitor is anonymous on a viewer-auth-off deck.
      //     Redirecting on those would create a /login ↔ /view bounce
      //     loop, because /login sees viewer-auth=off and bounces back.
      //
      // Path-based classification keeps the rule local to the client.
      // The server already enforces the actual policy; this is just a
      // UX choice about which failures should kick the user back to
      // the login page versus stay quiet.
      if (resp.status === 401 && url.indexOf('/api/presence/') === -1) {
        // Drop authUser too: leaving it behind made startViewerPresence
        // think we were still logged in after a viewer-auth-off /login
        // bounce, so it heartbeated with no token → 401 every 60s.
        sessionStorage.removeItem('slides:authToken');
        sessionStorage.removeItem('slides:authCsrf');
        sessionStorage.removeItem('slides:authUser');
        location.href = '/login?next=' + encodeURIComponent(
          location.pathname + location.search + location.hash);
      }
      return resp;
    });
  };
})();
