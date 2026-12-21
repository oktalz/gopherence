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
// Token grammar mirrors handlers/placeholders.go — keep the two in sync.
(function (global) {
  const TOKEN_RE = /\{\{\s*((?:user|header)\.[A-Za-z0-9_.-]+)\s*(?:\|([^{}]*))?\}\}/g;
  // .el-code blocks are filled separately in fill(); inline `code` in prose is filled as text.
  const SKIP_TEXT = '.el-code, textarea, script, style';
  const OPTED = '[data-placeholders="1"]';

  let vars = {};
  let readyP = null;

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
      const v = vars[key.toLowerCase()];
      return v ? String(v) : (fb || '').trim();
    });
  }

  // fill replaces tokens under root. Code blocks are rewritten as plain text
  // (call before Prism highlights them); prose text nodes are rewritten in
  // place. Values only ever land as text, never as HTML.
  function fill(root) {
    if (!root) return;
    const opted = Array.from(root.querySelectorAll(OPTED));
    if (root.matches && root.matches(OPTED)) opted.push(root);
    opted.filter(n => n.classList.contains('el-code')).forEach(node => {
      let found = false;
      node.querySelectorAll('code, textarea').forEach(el => {
        const prop = el.tagName === 'TEXTAREA' ? 'value' : 'textContent';
        const src = el[prop];
        if (!has(src)) return;
        el[prop] = expand(src);
        found = true;
      });
      if (found) node.dataset.personal = '1';
    });
    opted.filter(n => n.classList.contains('el-text')).forEach(node => {
      const walker = document.createTreeWalker(node, NodeFilter.SHOW_TEXT, {
        acceptNode: n => (n.nodeValue.indexOf('{{') === -1 || (n.parentElement && n.parentElement.closest(SKIP_TEXT)))
          ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT,
      });
      const hits = [];
      while (walker.nextNode()) hits.push(walker.currentNode);
      hits.forEach(n => { n.nodeValue = expand(n.nodeValue); });
    });
  }

  global.SlidesVars = { load, fill, expand, has, identityHeaders };
})(window);
