// Lazy loader for the heavy renderer libraries (mermaid ~5 MB, KaTeX, the
// chart renderer, QR) used by the editor and presenter. A page fetches and
// parses a library only once a slide actually contains the matching element,
// so a deck without diagrams never pays for mermaid. The viewer has its own
// inline copy of this (its offline HTML bundle rewrites /static/ paths only
// in specific files).
//
//   SlidesLibs.has(name)    -> true once the library is usable
//   SlidesLibs.ensure(name) -> Promise, resolves when it is; memoised, so a
//                              library is fetched at most once per page
//
// name is one of 'mermaid', 'katex', 'chart', 'qrcode'.
window.SlidesLibs = (function () {
  const cache = new Map();

  function loadScript(src) {
    let p = cache.get(src);
    if (p) return p;
    p = new Promise((resolve, reject) => {
      const s = document.createElement('script');
      s.src = src;
      s.onload = () => resolve();
      s.onerror = () => { cache.delete(src); reject(new Error('failed to load ' + src)); };
      document.head.appendChild(s);
    });
    cache.set(src, p);
    return p;
  }

  function loadCSS(href) {
    let p = cache.get(href);
    if (p) return p;
    p = new Promise(resolve => {
      const l = document.createElement('link');
      l.rel = 'stylesheet';
      l.href = href;
      // A failed stylesheet must not block the library's JS from wiring.
      l.onload = () => resolve();
      l.onerror = () => resolve();
      document.head.appendChild(l);
    });
    cache.set(href, p);
    return p;
  }

  const libs = {
    mermaid: {
      has: () => !!window.mermaid,
      // mermaid-render.js re-initializes per render; this just makes sure
      // mermaid never auto-scans the page if it lands before window load.
      load: () => loadScript('/static/mermaid/mermaid.min.js').then(() => {
        if (window.mermaid) window.mermaid.initialize({ startOnLoad: false, securityLevel: 'strict' });
      }),
    },
    katex: {
      // macros.js is tiny and must be in place before the first render.
      has: () => !!window.katex && !!window.KATEX_MACROS,
      load: () => Promise.all([
        loadCSS('/static/katex/katex.min.css'),
        loadScript('/static/katex/katex.min.js'),
        loadScript('/static/katex/macros.js'),
      ]),
    },
    chart: {
      has: () => !!(window.Slides && window.Slides.chart),
      load: () => loadScript('/static/chart.js'),
    },
    qrcode: {
      has: () => typeof window.qrcode === 'function',
      load: () => loadScript('/static/qrcode/qrcode.min.js'),
    },
  };

  const pending = new Map();

  function has(name) {
    const l = libs[name];
    return !!l && l.has();
  }

  function ensure(name) {
    const l = libs[name];
    if (!l) return Promise.reject(new Error('unknown library ' + name));
    if (l.has()) return Promise.resolve();
    let p = pending.get(name);
    if (!p) {
      p = l.load().then(() => { pending.delete(name); });
      p.catch(() => pending.delete(name)); // allow a retry after a failed fetch
      pending.set(name, p);
    }
    return p;
  }

  return { has, ensure };
})();
