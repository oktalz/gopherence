// Per-element Prism themes. Each `el-code` element with `data-code-theme="X"`
// is scoped under `.code-theme-X` so multiple themes can coexist on one page
// without the deck-wide theme stomping them.
//
// Strategy: fetch the upstream Prism stylesheet, rewrite every selector to
// require an ancestor with the scope class, then inject the rewritten CSS as
// a <style data-scoped-theme="X">. Each theme is injected at most once per
// page.
(function () {
  const loaded = new Map(); // name -> Promise<void>

  // Rewrite a Prism stylesheet so every rule lives under `.code-theme-<name>`.
  // We don't try to be a full CSS parser — Prism's vendored themes are flat
  // selector lists with no @media / @keyframes / nested rules, so a simple
  // brace walker is enough. If a rule turns out to be an at-rule we just
  // emit it untouched (better to leak slightly than break the page).
  function scopeCSS(css, scope) {
    const out = [];
    let i = 0;
    const n = css.length;
    while (i < n) {
      // Skip comments.
      if (css[i] === '/' && css[i + 1] === '*') {
        const end = css.indexOf('*/', i + 2);
        if (end === -1) break;
        i = end + 2;
        continue;
      }
      // Skip whitespace at the boundary.
      const wsStart = i;
      while (i < n && /\s/.test(css[i])) i++;
      if (i >= n) break;
      // At-rules: emit as-is up to and including their block (if any) or `;`.
      if (css[i] === '@') {
        const semi = css.indexOf(';', i);
        const open = css.indexOf('{', i);
        if (open === -1 || (semi !== -1 && semi < open)) {
          // Single-line at-rule (e.g. @import).
          if (semi === -1) break;
          out.push(css.slice(wsStart, semi + 1));
          i = semi + 1;
          continue;
        }
        // Block at-rule — find matching closing brace.
        let depth = 0;
        let j = open;
        for (; j < n; j++) {
          if (css[j] === '{') depth++;
          else if (css[j] === '}') {
            depth--;
            if (depth === 0) { j++; break; }
          }
        }
        out.push(css.slice(wsStart, j));
        i = j;
        continue;
      }
      // Normal rule: read selector list up to `{`, then body up to `}`.
      const open = css.indexOf('{', i);
      if (open === -1) break;
      const close = css.indexOf('}', open);
      if (close === -1) break;
      const selectors = css.slice(i, open);
      const body = css.slice(open, close + 1);
      const scoped = selectors
        .split(',')
        .map(sel => {
          const s = sel.trim();
          if (!s) return s;
          return scope + ' ' + s;
        })
        .filter(Boolean)
        .join(',');
      out.push(scoped + body);
      i = close + 1;
    }
    return out.join('\n');
  }

  function loadScopedTheme(name) {
    if (!name) return Promise.resolve();
    if (loaded.has(name)) return loaded.get(name);
    const p = fetch('/static/prism/' + name + '.min.css', { cache: 'force-cache' })
      .then(r => {
        if (!r.ok) throw new Error('failed to load ' + name + ': ' + r.status);
        return r.text();
      })
      .then(css => {
        // Replace if we already injected an older version (e.g. cache flush).
        const existing = document.querySelector('style[data-scoped-theme="' + name + '"]');
        const style = existing || document.createElement('style');
        style.setAttribute('data-scoped-theme', name);
        style.textContent = scopeCSS(css, '.code-theme-' + name);
        if (!existing) document.head.appendChild(style);
      })
      .catch(err => {
        // Drop the cached failure so a later attempt can retry.
        loaded.delete(name);
        console.warn('scoped-loader:', err);
      });
    loaded.set(name, p);
    return p;
  }

  // Scan a subtree for elements that opt into a per-element theme via
  // class="code-theme-<name>" and ensure each referenced theme is loaded.
  function applyScopedThemes(root) {
    if (!root) return;
    const names = new Set();
    const re = /(?:^|\s)code-theme-([\w-]+)/;
    const nodes = root.querySelectorAll('[class*="code-theme-"]');
    nodes.forEach(el => {
      const m = re.exec(el.className || '');
      if (m) names.add(m[1]);
    });
    names.forEach(loadScopedTheme);
  }

  window.SlidesPrismScoped = { loadScopedTheme, applyScopedThemes, scopeCSS };
})();
