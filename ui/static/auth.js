// Shared auth client for the editor and viewer. Owns:
//   - the bearer token (in sessionStorage so it survives soft navigation but
//     dies on tab close)
//   - the modal dialog that asks the user to set or enter the passcode
//   - authedFetch(): a fetch wrapper that injects the bearer header and pops
//     the dialog on 401, retrying once
//
// Username can vary per session; the passcode is what's checked. The server
// keeps tokens in memory only.

(function (global) {
  const TOKEN_KEY = 'slides:authToken';
  const CSRF_KEY  = 'slides:authCsrf';
  const USER_KEY  = 'slides:authUser';
  const ROLE_KEY  = 'slides:authRole';

  // Cross-tab handoff via URL fragment. The editor tab embeds its session
  // in links like `/view#slides-auth=<token>:<csrf>:<role>:<user>` so a
  // newly opened child tab can inherit the session at open time without
  // promoting auth state to localStorage (which would clobber across tabs).
  // The fragment never reaches the server; we strip it immediately after
  // consuming so it doesn't linger in history or get copied accidentally.
  //
  // Runs at script-load so any inline shim (e.g. viewer.html's monkey-patched
  // fetch) that reads sessionStorage later sees the handoff already applied.
  function consumeHandoff() {
    const h = global.location && global.location.hash;
    if (!h || h.indexOf('slides-auth=') === -1) return;
    // The handoff may sit alongside another fragment (e.g. an existing
    // anchor target). Parse the hash as a query string after the leading '#'.
    const params = new URLSearchParams(h.slice(1));
    const raw = params.get('slides-auth');
    if (!raw) return;
    params.delete('slides-auth');
    const parts = raw.split(':');
    const tok = parts[0] || '';
    const csrf = parts[1] || '';
    const role = parts[2] || '';
    const user = parts[3] ? decodeURIComponent(parts[3]) : '';
    if (tok) sessionStorage.setItem(TOKEN_KEY, tok);
    if (csrf) sessionStorage.setItem(CSRF_KEY, csrf);
    if (role) sessionStorage.setItem(ROLE_KEY, role);
    if (user) sessionStorage.setItem(USER_KEY, user);
    // Reconstruct the URL without the handoff param. history.replaceState so
    // the fragment doesn't sit in the address bar or browser history.
    const rest = params.toString();
    const newHash = rest ? '#' + rest : '';
    try {
      global.history.replaceState(null, '',
        global.location.pathname + global.location.search + newHash);
    } catch {}
  }
  consumeHandoff();

  // ---------- Cross-tab session sharing ----------
  // sessionStorage is per-tab by design (so an editor tab and a viewer tab
  // don't clobber each other). But a presenter who opens or refreshes a
  // *second* tab of the same deck in the same browser shouldn't have to log in
  // again. We bridge tabs with a BroadcastChannel: a tab with no session asks
  // its siblings for one, and any tab that logs in announces its session. We
  // only ever *fill in* a missing session — never overwrite one a tab already
  // holds — so per-tab isolation still holds for a tab that deliberately
  // carries a different login. Cross-origin/other-browser tabs share nothing,
  // which is the intended boundary.
  const SYNC_CHANNEL = 'slides:auth-sync';
  function snapshotSession() {
    return {
      token: sessionStorage.getItem(TOKEN_KEY) || '',
      csrf:  sessionStorage.getItem(CSRF_KEY)  || '',
      role:  sessionStorage.getItem(ROLE_KEY)  || '',
      user:  sessionStorage.getItem(USER_KEY)  || '',
    };
  }
  function adoptSession(s) {
    if (!s || !s.token) return false;
    if (sessionStorage.getItem(TOKEN_KEY)) return false; // never clobber
    sessionStorage.setItem(TOKEN_KEY, s.token);
    if (s.csrf) sessionStorage.setItem(CSRF_KEY, s.csrf);
    if (s.role) sessionStorage.setItem(ROLE_KEY, s.role);
    if (s.user) sessionStorage.setItem(USER_KEY, s.user);
    return true;
  }
  let syncChannel = null;
  try { syncChannel = new BroadcastChannel(SYNC_CHANNEL); } catch {}
  if (syncChannel) {
    syncChannel.onmessage = ev => {
      const m = (ev && ev.data) || {};
      if (m.type === 'request') {
        const s = snapshotSession();
        if (s.token) syncChannel.postMessage({ type: 'session', session: s });
      } else if (m.type === 'session') {
        // Silently fill in a missing session; it takes effect on this tab's
        // next load (the viewer derives its rights once at load, on purpose).
        adoptSession(m.session);
      }
    };
  }
  function broadcastSession() {
    if (!syncChannel) return;
    const s = snapshotSession();
    if (s.token) syncChannel.postMessage({ type: 'session', session: s });
  }
  // Ask sibling tabs for a session if this tab loaded without one. The reply
  // arrives asynchronously and is stored silently; it takes effect on this
  // tab's next load (the viewer derives its rights once at load, on purpose).
  if (syncChannel && !sessionStorage.getItem(TOKEN_KEY)) {
    syncChannel.postMessage({ type: 'request' });
  }

  // Build an href that carries the current tab's session in its fragment.
  // Used by the editor for its View/Presenter/Print/Admin links so the new
  // tab inherits the session without prompting. Caller-side guard: only
  // emit the handoff for same-origin paths and only when we actually have
  // a session to share — otherwise return the input unchanged.
  function withSessionHandoff(href) {
    if (typeof href !== 'string' || !href.startsWith('/')) return href;
    const tok = sessionStorage.getItem(TOKEN_KEY) || '';
    const csrf = sessionStorage.getItem(CSRF_KEY) || '';
    if (!tok || !csrf) return href;
    const role = sessionStorage.getItem(ROLE_KEY) || '';
    const user = sessionStorage.getItem(USER_KEY) || '';
    const payload = [tok, csrf, role, encodeURIComponent(user)].join(':');
    // Preserve any existing fragment by merging into the same #query block.
    const hashIdx = href.indexOf('#');
    if (hashIdx === -1) return href + '#slides-auth=' + payload;
    const base = href.slice(0, hashIdx);
    const existing = href.slice(hashIdx + 1);
    const sep = existing ? '&' : '';
    return base + '#slides-auth=' + payload + sep + existing;
  }

  // sessionStorage is per-tab. That's the whole point of storing both the
  // bearer and the CSRF token there: a presenter can have an editor tab and
  // a viewer tab open against the same deck without one tab's login
  // clobbering the other's session. Cookies (origin-wide) would defeat this.
  //
  // Security model: the bearer is in sessionStorage, attached as
  // `Authorization: Bearer …`; the CSRF token is also in sessionStorage,
  // attached as `X-CSRF-Token` on mutating requests. The server pairs them
  // 1:1 — a request must present both, both keyed to the same session.
  // sessionStorage is same-origin and per-tab, so a cross-origin attacker
  // can't read or write either one (XSS in our own page would read both —
  // CSP keeps that surface tight).
  const getToken = () => sessionStorage.getItem(TOKEN_KEY) || '';
  const getCsrf  = () => sessionStorage.getItem(CSRF_KEY)  || '';
  const setToken = (t, csrf, u) => {
    if (t)    sessionStorage.setItem(TOKEN_KEY, t);    else sessionStorage.removeItem(TOKEN_KEY);
    if (csrf) sessionStorage.setItem(CSRF_KEY, csrf);  else sessionStorage.removeItem(CSRF_KEY);
    if (u) {
      sessionStorage.setItem(USER_KEY, u);
      localStorage.setItem('slides:lastUser', u);
    }
  };

  // ---------- Modal ----------
  let modalEl = null;
  let modalResolve = null;

  function ensureModal() {
    if (modalEl) return modalEl;
    const wrap = document.createElement('div');
    wrap.id = 'auth-modal';
    wrap.style.cssText = 'position:fixed;inset:0;z-index:99999;display:none;' +
      'align-items:center;justify-content:center;background:rgba(0,0,0,0.55);' +
      'font:14px/1.4 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;';
    wrap.innerHTML = `
      <div class="auth-card" style="background:#1f1f1f;color:#eee;border:1px solid #333;
           border-radius:6px;padding:24px;min-width:360px;max-width:420px;
           box-shadow:0 8px 32px rgba(0,0,0,0.5);">
        <h2 style="margin:0 0 4px;font-size:18px;">Unlock</h2>
        <p style="margin:0 0 16px;color:#aaa;font-size:13px;">This deck requires a passcode to edit, run terminals, or save files.</p>
        <label style="display:block;margin-bottom:8px;color:#aaa;font-size:12px;
               text-transform:uppercase;letter-spacing:0.5px;">Email</label>
        <input id="auth-user" type="email" autocomplete="email"
               placeholder="you@example.com"
               style="width:100%;box-sizing:border-box;background:#111;color:#eee;
                      border:1px solid #444;border-radius:4px;padding:8px;
                      font:inherit;margin-bottom:12px;">
        <label style="display:block;margin-bottom:8px;color:#aaa;font-size:12px;
               text-transform:uppercase;letter-spacing:0.5px;">Passcode</label>
        <input id="auth-pass" type="password" autocomplete="current-password"
               style="width:100%;box-sizing:border-box;background:#111;color:#eee;
                      border:1px solid #444;border-radius:4px;padding:8px;
                      font:inherit;">
        <div id="auth-err" style="margin-top:10px;color:#ff8080;font-size:13px;min-height:18px;"></div>
        <div style="display:flex;gap:8px;justify-content:flex-end;margin-top:16px;">
          <button id="auth-cancel" type="button"
                  style="background:#333;color:#eee;border:1px solid #555;border-radius:4px;
                         padding:8px 14px;cursor:pointer;font:inherit;">Cancel</button>
          <button id="auth-ok" type="button"
                  style="background:#3a6a3a;color:#fff;border:1px solid #4a7a4a;border-radius:4px;
                         padding:8px 14px;cursor:pointer;font:inherit;">OK</button>
        </div>
      </div>`;
    document.body.appendChild(wrap);
    modalEl = wrap;
    const $ = id => modalEl.querySelector('#' + id);

    $('auth-cancel').onclick = () => {
      hideModal();
      if (modalResolve) { modalResolve(null); modalResolve = null; }
    };
    $('auth-ok').onclick = submitModal;
    [$('auth-user'), $('auth-pass')].forEach(input => {
      input.addEventListener('keydown', e => {
        if (e.key === 'Enter') { e.preventDefault(); submitModal(); }
        if (e.key === 'Escape') {
          e.preventDefault();
          hideModal();
          if (modalResolve) { modalResolve(null); modalResolve = null; }
        }
      });
    });
    return modalEl;
  }

  function showError(msg) {
    const err = modalEl.querySelector('#auth-err');
    err.textContent = msg || '';
  }

  function showModal(state) {
    ensureModal();
    const $ = id => modalEl.querySelector('#' + id);
    // Prefill from this tab's active session first (re-prompt after token
    // expiry should land on the same user), then this browser's last
    // sign-in. Never the server's stored username — that's the deck's
    // initial creator and is shared across every visitor.
    $('auth-user').value = state.username
      || sessionStorage.getItem(USER_KEY)
      || localStorage.getItem('slides:lastUser')
      || '';
    $('auth-pass').value = '';
    showError('');
    modalEl.style.display = 'flex';
    setTimeout(() => $('auth-user').focus(), 30);
  }

  function hideModal() {
    if (modalEl) modalEl.style.display = 'none';
  }

  async function submitModal() {
    const $ = id => modalEl.querySelector('#' + id);
    const username = $('auth-user').value.trim().toLowerCase();
    const passcode = $('auth-pass').value;
    if (!username) { showError('Email is required.'); return; }
    if (!/^\S+@\S+\.\S+$/.test(username)) { showError('Please enter a valid email address.'); return; }
    if (!passcode)  { showError('Passcode is required.'); return; }
    try {
      const resp = await fetch('/api/passcode/verify', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username, passcode }),
      });
      if (!resp.ok) { showError(await resp.text() || 'Incorrect passcode.'); return; }
      const j = await resp.json();
      setToken(j.token, j.csrf, username);
      // Persist the role so editor-only affordances (terminal Run buttons,
      // presenting) can distinguish an editor login from a viewer one, and
      // share the fresh session with sibling tabs of this browser.
      if (j.role) sessionStorage.setItem(ROLE_KEY, j.role);
      broadcastSession();
      hideModal();
      if (modalResolve) { modalResolve(j.token); modalResolve = null; }
    } catch (e) { showError('Network error: ' + e.message); }
  }

  // Returns a promise that resolves with the token (or null if cancelled, or
  // 'no-admin' when the server is running with auth disabled).
  async function ensureToken() {
    if (getToken()) return getToken();
    const status = await fetch('/api/passcode/status').then(r => r.json()).catch(() => ({}));
    if (status.noAdmin) return 'no-admin';
    return new Promise(resolve => {
      modalResolve = resolve;
      showModal({});
    });
  }

  // authedFetch: like fetch, but injects the bearer token, attaches the CSRF
  // double-submit header on mutating methods, and re-prompts on 401 (then
  // retries once). The wrapped call returns the second response. When the
  // server runs with --no-admin we skip the bearer header entirely.
  async function authedFetch(input, init = {}) {
    const method = (init.method || 'GET').toUpperCase();
    const mutating = method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS';
    const doFetch = async () => {
      const t = getToken();
      const headers = new Headers(init.headers || {});
      if (t && t !== 'no-admin') headers.set('Authorization', 'Bearer ' + t);
      if (mutating) {
        const csrf = getCsrf();
        if (csrf) headers.set('X-CSRF-Token', csrf);
      }
      // credentials: 'same-origin' - the proxy in front needs its session cookie.
      // Auth is sessionStorage-only, so cookies sneaking in could only cause
      // confusion (e.g. a leftover cookie from a different session causing
      // the server to look up the wrong bearer).
      return fetch(input, { ...init, headers, credentials: init.credentials || 'same-origin' });
    };
    let resp = await doFetch();
    if (resp.status !== 401) return resp;
    if (getToken() === 'no-admin') return resp; // shouldn't happen, but don't loop
    // 401 means the server evicted our session (or we never had one). Drop
    // local state, prompt, and retry once.
    setToken('', '', '');
    const tok = await ensureToken();
    if (!tok) return resp; // user cancelled — return the original 401
    return doFetch();
  }

  global.SlidesAuth = {
    getToken,
    getCsrf,
    ensureToken,
    authedFetch,
    showModal,
    hideModal,
    withSessionHandoff,
  };
})(window);
