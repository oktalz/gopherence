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
  const USER_KEY  = 'slides:authUser';

  const getToken = () => sessionStorage.getItem(TOKEN_KEY) || '';
  const setToken = (t, u) => {
    if (t) sessionStorage.setItem(TOKEN_KEY, t); else sessionStorage.removeItem(TOKEN_KEY);
    if (u) sessionStorage.setItem(USER_KEY, u);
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
        <h2 id="auth-title" style="margin:0 0 4px;font-size:18px;">Unlock</h2>
        <p id="auth-sub" style="margin:0 0 16px;color:#aaa;font-size:13px;"></p>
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
        <div id="auth-pass2-row" style="display:none;margin-top:12px;">
          <label style="display:block;margin-bottom:8px;color:#aaa;font-size:12px;
                 text-transform:uppercase;letter-spacing:0.5px;">Confirm passcode</label>
          <input id="auth-pass2" type="password" autocomplete="new-password"
                 style="width:100%;box-sizing:border-box;background:#111;color:#eee;
                        border:1px solid #444;border-radius:4px;padding:8px;
                        font:inherit;">
        </div>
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
    [$('auth-user'), $('auth-pass'), $('auth-pass2')].forEach(input => {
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
    const setMode = state.set;
    $('auth-title').textContent = setMode ? 'Set passcode' : 'Unlock';
    $('auth-sub').textContent = setMode
      ? 'No passcode is configured for this deck yet. Enter your email and a passcode now — your email is used for the avatar (Gravatar) and labelling collaborator presence.'
      : 'This deck requires a passcode to edit, run terminals, or save files.';
    $('auth-pass2-row').style.display = setMode ? 'block' : 'none';
    $('auth-user').value = state.username || sessionStorage.getItem(USER_KEY) || '';
    $('auth-pass').value = '';
    $('auth-pass2').value = '';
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
    const setMode = $('auth-pass2-row').style.display !== 'none';
    if (!username) { showError('Email is required.'); return; }
    if (!/^\S+@\S+\.\S+$/.test(username)) { showError('Please enter a valid email address.'); return; }
    if (!passcode)  { showError('Passcode is required.'); return; }
    if (setMode) {
      if (passcode.length < 4) { showError('Passcode must be at least 4 characters.'); return; }
      if (passcode !== $('auth-pass2').value) { showError('Passcodes do not match.'); return; }
      try {
        const resp = await fetch('/api/passcode/set', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ username, passcode }),
        });
        if (!resp.ok) { showError(await resp.text() || 'Failed to set passcode.'); return; }
        const j = await resp.json();
        setToken(j.token, username);
        hideModal();
        if (modalResolve) { modalResolve(j.token); modalResolve = null; }
      } catch (e) { showError('Network error: ' + e.message); }
    } else {
      try {
        const resp = await fetch('/api/passcode/verify', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ username, passcode }),
        });
        if (!resp.ok) { showError(await resp.text() || 'Incorrect passcode.'); return; }
        const j = await resp.json();
        setToken(j.token, username);
        hideModal();
        if (modalResolve) { modalResolve(j.token); modalResolve = null; }
      } catch (e) { showError('Network error: ' + e.message); }
    }
  }

  // Returns a promise that resolves with the token (or null if cancelled, or
  // 'no-admin' when the server is running with auth disabled).
  async function ensureToken() {
    if (getToken()) return getToken();
    const status = await fetch('/api/passcode/status').then(r => r.json()).catch(() => ({ set: false }));
    if (status.noAdmin) return 'no-admin';
    return new Promise(resolve => {
      modalResolve = resolve;
      showModal({ set: !status.set, username: status.username });
    });
  }

  // authedFetch: like fetch, but injects the bearer token and re-prompts on
  // 401 (then retries once). The wrapped call returns the second response.
  // When the server runs with --no-admin we skip the bearer header entirely.
  async function authedFetch(input, init = {}) {
    const doFetch = async () => {
      const t = getToken();
      const headers = new Headers(init.headers || {});
      if (t && t !== 'no-admin') headers.set('Authorization', 'Bearer ' + t);
      return fetch(input, { ...init, headers });
    };
    let resp = await doFetch();
    if (resp.status !== 401) return resp;
    if (getToken() === 'no-admin') return resp; // shouldn't happen, but don't loop
    // Prompt + retry once.
    setToken('', '');
    const tok = await ensureToken();
    if (!tok) return resp; // user cancelled — return the original 401
    return doFetch();
  }

  global.SlidesAuth = {
    getToken,
    ensureToken,
    authedFetch,
    showModal,
    hideModal,
  };
})(window);
