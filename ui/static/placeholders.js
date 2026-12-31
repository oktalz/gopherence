// Session placeholders for slide text and code: {{user.name}},
// {{user.field.phone|n/a}}, {{header.X-Remote-User}}, ...
//
// Values come from /api/me (`vars`) for the current session; tokens are
// filled in the rendered DOM before Prism runs. Rendered slide HTML itself
// stays identical for everyone, so server-side caches are unaffected.
// A token with no value takes its fallback (after `|`) or becomes empty —
// that is also what print / export / anonymous viewers see.
//
// Opt-in: only elements whose content has placeholders=true (rendered with
// data-placeholders="1") are filled; braces anywhere else stay literal.
//
// Filled code elements get data-personal="1"; the viewer marks a run that
// splices such code as private (not broadcast, not persisted). The server
// re-expands spliced code and commands from the admin's own session, so
// what runs never depends on values the browser supplies.
//
// {{session.<name>}} values are the viewer's own: set here by an "ask" click
// action, an input element or a terminal's captured result, kept in this browser (the tab, or
// localStorage when remembered) and sent along with each run request.
// Because they change after a slide is painted, fill() keeps each token's
// original text so refill() can paint the new values in place.
//
// Token grammar mirrors handlers/placeholders.go — keep the two in sync.
(function (global) {
  const TOKEN_RE = /\{\{\s*((?:user|header|session)\.[A-Za-z0-9_.-]+)\s*(?:\|([^{}]*))?\}\}/g;
  // .el-code blocks are filled separately in fill(); inline `code` in prose is filled as text.
  const SKIP_TEXT = '.el-code, textarea, script, style';
  const OPTED = '[data-placeholders="1"]';

  let vars = {};
  let readyP = null;

  // Session values: tab storage wins over remembered (localStorage) ones.
  // Names are case-insensitive (lowercased), as on the server.
  const STORE_KEY = 'slides:sessionVars';
  const NAME_RE = /^[A-Za-z0-9_.-]{1,64}$/;
  function readStore(st) {
    let o;
    try { o = JSON.parse(st.getItem(STORE_KEY) || '{}'); } catch { return {}; }
    if (!o || typeof o !== 'object') return {};
    const out = {};
    for (const [k, v] of Object.entries(o)) if (NAME_RE.test(k)) out[k.toLowerCase()] = String(v);
    return out;
  }
  let local = {};
  try { local = { ...readStore(localStorage), ...readStore(sessionStorage) }; } catch {}

  // session returns the values to send with a run request.
  function session() { return { ...local }; }

  // set stores one value; remember keeps it across browser restarts.
  function set(name, value, remember) {
    if (!NAME_RE.test(name)) return;
    name = name.toLowerCase();
    value = String(value == null ? '' : value).slice(0, 4096);
    local[name] = value;
    try {
      const st = remember ? localStorage : sessionStorage;
      const o = readStore(st); o[name] = value; st.setItem(STORE_KEY, JSON.stringify(o));
    } catch {}
  }

  // pick reads one value out of JSON output by dot path ("items.0.name");
  // an empty path gives the whole output. Undefined when it does not resolve.
  function pick(output, path) {
    output = String(output || '').trim();
    if (!path) return output;
    let v;
    try { v = JSON.parse(output); } catch { return undefined; }
    for (const part of path.split('.')) {
      if (part === '') continue;
      if (v == null || typeof v !== 'object') return undefined;
      v = v[part];
    }
    if (v === undefined || v === null) return undefined;
    return typeof v === 'object' ? JSON.stringify(v) : String(v);
  }

  // ask opens a small dialog for fields [{name, label, required}] and stores
  // the answers. Resolves true when values were saved.
  function ask(fields, remember) {
    fields = (Array.isArray(fields) ? fields : []).filter(f => f && NAME_RE.test(f.name));
    if (!fields.length || typeof HTMLDialogElement === 'undefined') return Promise.resolve(false);
    return new Promise(resolve => {
      const dlg = document.createElement('dialog');
      dlg.style.cssText = 'border:1px solid #445;border-radius:8px;padding:20px;background:#1b2433;color:#e6edf5;font:16px system-ui,sans-serif;min-width:320px;max-width:90vw';
      const form = document.createElement('form');
      form.method = 'dialog';
      fields.forEach((f, i) => {
        const label = document.createElement('label');
        label.style.cssText = 'display:block;margin-bottom:12px';
        label.textContent = f.label || f.name;
        const input = document.createElement('input');
        input.type = 'text'; input.name = f.name; input.required = !!f.required;
        input.maxLength = 4096; input.value = local[f.name.toLowerCase()] || '';
        input.autocomplete = 'off'; if (i === 0) input.autofocus = true;
        input.style.cssText = 'display:block;width:100%;box-sizing:border-box;margin-top:4px;padding:8px;font:inherit;color:inherit;background:#0f1622;border:1px solid #445;border-radius:4px';
        label.appendChild(input); form.appendChild(label);
      });
      const row = document.createElement('div');
      row.style.cssText = 'display:flex;gap:8px;justify-content:flex-end';
      const cancel = document.createElement('button');
      cancel.type = 'button'; cancel.textContent = 'Cancel'; cancel.onclick = () => dlg.close('cancel');
      const ok = document.createElement('button');
      ok.type = 'submit'; ok.value = 'ok'; ok.textContent = 'Save';
      [cancel, ok].forEach(b => { b.style.cssText = 'padding:8px 16px;font:inherit;border-radius:4px;border:1px solid #445;cursor:pointer'; row.appendChild(b); });
      form.appendChild(row); dlg.appendChild(form);
      // Keys typed here must not reach the viewer's slide shortcuts.
      ['keydown', 'keyup', 'keypress'].forEach(t => dlg.addEventListener(t, e => e.stopPropagation()));
      dlg.addEventListener('close', () => {
        const saved = dlg.returnValue === 'ok';
        if (saved) form.querySelectorAll('input').forEach(inp => set(inp.name, inp.value, remember));
        dlg.remove();
        resolve(saved);
      });
      document.body.appendChild(dlg);
      dlg.showModal();
    });
  }

  // load fetches this session's values once. Never prompts for login: an
  // anonymous viewer simply gets no values (fallbacks apply). opts.anonymous
  // skips the request entirely (print / export render fallbacks only).
  // identityHeaders: in --no-admin mode the server names the caller from
  // X-Slides-Username (the email the editor asks for); with real auth the
  // server ignores it. Sent on /api/me and on runs so display and execution
  // agree on who "{{user.name}}" is.
  function identityHeaders() {
    const h = {};
    try {
      const email = (localStorage.getItem('slides.email') || '').trim().toLowerCase();
      if (email) h['X-Slides-Username'] = email;
    } catch {}
    return h;
  }

  function load(opts) {
    if (readyP) return readyP;
    if (opts && opts.anonymous) return (readyP = Promise.resolve(vars));
    const headers = identityHeaders();
    try {
      const t = sessionStorage.getItem('slides:authToken');
      if (t && t !== 'no-admin') headers.Authorization = 'Bearer ' + t;
    } catch {}
    readyP = fetch('/api/me', { headers, credentials: 'same-origin', cache: 'no-store' })
      .then(r => (r.ok ? r.json() : null))
      .then(me => { vars = (me && me.vars && typeof me.vars === 'object') ? me.vars : {}; return vars; })
      .catch(() => vars);
    return readyP;
  }

  function has(s) {
    if (!s || s.indexOf('{{') === -1) return false;
    TOKEN_RE.lastIndex = 0;
    return TOKEN_RE.test(s);
  }

  function expand(s) {
    if (!has(s)) return s;
    TOKEN_RE.lastIndex = 0;
    return s.replace(TOKEN_RE, (_, key, fb) => {
      const v = key.slice(0, 8).toLowerCase() === 'session.' ? local[key.slice(8).toLowerCase()] : vars[key.toLowerCase()];
      return v ? String(v) : (fb || '').trim();
    });
  }

  // fill replaces tokens under root. Code blocks are rewritten as plain text
  // (call before Prism highlights them); prose text nodes are rewritten in
  // place. Values only ever land as text, never as HTML. Each filled node
  // keeps its original text (_tpl) and what was painted (_out) for refill().
  function fill(root, again) {
    if (!root) return;
    // Input fields first: an initial value must be known before tokens are painted.
    root.querySelectorAll('input.el-input-field[data-var]').forEach(inp => {
      const name = inp.dataset.var;
      if (!NAME_RE.test(name)) return;
      const key = name.toLowerCase();
      if (!inp._wired) {
        inp._wired = true;
        // The initial value counts until the viewer types; it is not stored.
        if (local[key] === undefined && inp.value) local[key] = inp.value;
        inp.addEventListener('input', () => { set(name, inp.value, inp.dataset.remember === '1'); refill(); });
      }
      if (inp !== document.activeElement && local[key] !== undefined) inp.value = local[key];
    });
    const opted = Array.from(root.querySelectorAll(OPTED));
    if (root.matches && root.matches(OPTED)) opted.push(root);
    opted.filter(n => n.classList.contains('el-code')).forEach(node => {
      let found = false;
      node.querySelectorAll('code, textarea').forEach(el => {
        const prop = el.tagName === 'TEXTAREA' ? 'value' : 'textContent';
        // Text the viewer edited since the last fill is theirs: leave it.
        if (el._tpl !== undefined && el[prop] !== el._out) return;
        const src = el._tpl !== undefined ? el._tpl : el[prop];
        if (!has(src)) return;
        found = true;
        const out = expand(src);
        el._tpl = src;
        if (el[prop] === out) { el._out = out; return; }
        el[prop] = el._out = out;
        if (!again) return;
        if (prop === 'value') el.dispatchEvent(new Event('input', { bubbles: true }));
        else if (global.Prism && el.className.indexOf('language-') !== -1) global.Prism.highlightElement(el);
      });
      if (found) node.dataset.personal = '1';
    });
    opted.filter(n => n.classList.contains('el-text')).forEach(node => {
      const walker = document.createTreeWalker(node, NodeFilter.SHOW_TEXT, {
        acceptNode: n => ((n._tpl === undefined && n.nodeValue.indexOf('{{') === -1) || (n.parentElement && n.parentElement.closest(SKIP_TEXT)))
          ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT,
      });
      const hits = [];
      while (walker.nextNode()) hits.push(walker.currentNode);
      hits.forEach(n => {
        if (n._tpl === undefined) { if (!has(n.nodeValue)) return; n._tpl = n.nodeValue; }
        n.nodeValue = expand(n._tpl);
      });
    });
  }

  // refill repaints already-filled slides after a session value changed.
  function refill() { fill(document.body, true); }

  global.SlidesVars = { load, fill, refill, expand, has, identityHeaders, session, set, ask, pick };
})(window);
