// Shared Mermaid element renderer for the viewer, presenter, editor canvas /
// rail thumbs and the print page (which the PDF/PNG export drives).
//
// One code path so every surface produces the same SVG for the same element.
// It owns the three things the call sites used to duplicate:
//
//  1. fonts.ready gating — mermaid sizes nodes from measured label text, so
//     rendering before the embedded Inter loads would lay out to fallback
//     metrics and node sizes would differ between surfaces.
//  2. The initialize() config (strict security, theme, font stack).
//  3. Gantt fit-to-box. The gantt renderer is the one diagram whose width is
//     not intrinsic: unless gantt.useWidth is set it reads the width of the
//     temporary body-level container mermaid.render() draws into — i.e. the
//     browser viewport — while its height is fixed by the task count. Left
//     alone, the same slide yields a 1280-wide chart on a laptop and a
//     3840-wide one on a 4K monitor, both then squeezed into the element box,
//     so bar height and text size change with the screen. We instead lay the
//     chart out in slide coordinates at the element box's aspect ratio: it
//     fills the box and its text size depends only on the box, the same way
//     every other diagram type's SVG scales to fit the box. Authors keep an
//     escape hatch — a `%%{init: {"gantt": {"useWidth": N}}}%%` directive in
//     the source overrides the site config and is left untouched.
//
// Loaded after mermaid.min.js (or lazily alongside it in the viewer); only
// needs window.mermaid at render time, not at load time.
window.SlidesMermaid = (function () {
  const FONT_FAMILY = '"Inter", -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif, "Noto Color Emoji"';
  // Layout width bounds for the fitted gantt, in slide px. The floor keeps a
  // tall, narrow box from collapsing the timeline below the 75+75px side
  // paddings mermaid reserves; the ceiling guards against sliver-thin boxes.
  const GANTT_MIN_WIDTH = 320;
  const GANTT_MAX_WIDTH = 16000;
  let seq = 0;

  function fontsReady() {
    return (document.fonts && document.fonts.ready) ? document.fonts.ready : Promise.resolve();
  }

  // boxSize returns the element box in slide px (CSS transforms on the
  // scaler don't affect client sizes, so this is screen-independent). Falls
  // back to the .el's inline width/height — both the server markup and the
  // editor's applyElementStyle set them — when the host isn't laid out yet:
  // the viewer wires the next slide while its scaler is still display:none.
  function boxSize(host) {
    let w = host.clientWidth, h = host.clientHeight;
    if (!(w > 0) || !(h > 0)) {
      const el = host.parentElement;
      if (el) {
        w = w > 0 ? w : parseFloat(el.style.width) || 0;
        h = h > 0 ? h : parseFloat(el.style.height) || 0;
      }
    }
    return { w, h };
  }

  function viewBoxOf(svg) {
    const m = /viewBox="\s*([-\d.]+)[ ,]+([-\d.]+)[ ,]+([-\d.]+)[ ,]+([-\d.]+)\s*"/.exec(svg);
    if (!m) return null;
    return { w: parseFloat(m[3]), h: parseFloat(m[4]) };
  }

  // isGanttSVG reads the diagram type mermaid stamps on every SVG. (Detecting
  // up front via mermaid.detectType() is unreliable: the detector registry is
  // populated lazily by the first render, so on a cold page it throws.)
  function isGanttSVG(svg) {
    return /\saria-roledescription="gantt"/.test(svg);
  }

  // Diagram keywords whose default layout became ELK in mermaid 12.
  const ELK_DEFAULT_TYPES = /^(flowchart|graph|flowchart-v2|classDiagram(-v2)?|stateDiagram(-v2)?|erDiagram|requirementDiagram|usecase\w*)$/;

  // diagramKeyword returns the first word of the diagram body, skipping a
  // YAML frontmatter block, %% comments/directives and blank lines.
  function diagramKeyword(source) {
    const body = String(source || '').replace(/^\s*---\r?\n[\s\S]*?\r?\n\s*---\s*(\r?\n|$)/, '');
    for (const line of body.split(/\r?\n/)) {
      const s = line.trim();
      if (!s || s.startsWith('%%')) continue;
      return s.split(/[\s;]/)[0];
    }
    return '';
  }

  // renderSVG runs one mermaid.render with a fresh site config. initialize()
  // resets to defaults each call, so per-render config never leaks.
  // `opts` is the resolved element/deck {theme, look, layout}. An unset look
  // is classic. layout only reaches the graph diagram types that moved to ELK
  // in mermaid 12, defaulting to dagre there — the pre-12 defaults, so
  // existing diagrams don't re-lay out or recolour. Other types get no layout
  // at all: a mindmap treats any site-level layout as an explicit request and
  // drops its cose-bilkent default for it. Frontmatter / init directives in
  // the source still override all of this.
  function renderSVG(id, source, opts, gantt) {
    const cfg = { startOnLoad: false, securityLevel: 'strict', theme: opts.theme || 'default', look: opts.look || 'classic', fontFamily: FONT_FAMILY };
    if (ELK_DEFAULT_TYPES.test(diagramKeyword(source))) cfg.layout = opts.layout || 'dagre';
    if (gantt) cfg.gantt = gantt;
    mermaid.initialize(cfg);
    return mermaid.render(id, source).then(r => r.svg);
  }

  // renderFitted draws the diagram, laying a gantt out so its aspect ratio
  // matches the element box. Every render passes gantt.useWidth = box width
  // (inert for other diagram types); if the result turns out to be a gantt,
  // that first pass has revealed its natural height (a function of the task
  // list only) and a second pass re-lays it out at height × box-aspect so the
  // SVG fills the box when scaled to fit. If the first pass comes back at a
  // width we didn't ask for, the source pins gantt.useWidth itself — the
  // author took control, keep their layout.
  function renderFitted(id, source, opts, host) {
    const box = boxSize(host);
    const W = Math.round(box.w), H = Math.round(box.h);
    if (!(W > 0) || !(H > 0)) return renderSVG(id, source, opts);
    return renderSVG(id, source, opts, { useWidth: W }).then(first => {
      if (!isGanttSVG(first)) return first;
      const vb = viewBoxOf(first);
      if (!vb || !(vb.h > 0) || Math.abs(vb.w - W) > 1) return first;
      const fit = Math.round(Math.min(GANTT_MAX_WIDTH, Math.max(GANTT_MIN_WIDTH, vb.h * W / H)));
      if (fit === W) return first;
      return renderSVG(id + '-fit', source, opts, { useWidth: fit });
    });
  }

  function placeSVG(host, svg) {
    host.innerHTML = svg;
    const sv = host.querySelector('svg');
    if (sv) {
      sv.style.maxWidth = '100%';
      sv.style.maxHeight = '100%';
      sv.style.width = '100%';
      sv.style.height = '100%';
    }
  }

  function showError(host, err) {
    host.textContent = 'Mermaid error: ' + (err && err.message || err);
    host.style.color = '#c00';
    host.style.whiteSpace = 'pre-wrap';
  }

  // render draws `source` into `host` (the .el-mermaid-render div sized to the
  // element box). Resolves once the SVG — or the error text — is in the DOM;
  // it never rejects, so callers that gate on it (print readiness) can't hang
  // on a bad diagram. `idPrefix` keeps SVG ids unique per surface. `opts` is
  // {theme, look, layout} (empty = built-in default); a bare string is taken
  // as the theme.
  function render(host, source, opts, idPrefix) {
    if (typeof opts === 'string' || !opts) opts = { theme: opts || '' };
    if (!window.mermaid) {
      host.textContent = '[mermaid library not loaded]';
      return Promise.resolve();
    }
    const id = (idPrefix || 'mermaid-') + (++seq);
    return fontsReady()
      .then(() => renderFitted(id, source, opts, host))
      .then(svg => placeSVG(host, svg))
      .catch(err => showError(host, err));
  }

  // wire renders every not-yet-wired .el-mermaid under root — the server
  // markup: a hidden .el-mermaid-source next to the .el-mermaid-render host,
  // theme/look/layout on data-mermaid-*. Resolves when all of them have settled.
  function wire(root, idPrefix) {
    if (!window.mermaid || !root) return Promise.resolve();
    const waits = [];
    root.querySelectorAll('.el-mermaid').forEach(node => {
      if (node.dataset.wired) return;
      node.dataset.wired = '1';
      const src = node.querySelector('.el-mermaid-source');
      const host = node.querySelector('.el-mermaid-render');
      if (!src || !host) return;
      waits.push(render(host, src.textContent || '', {
        theme: node.dataset.mermaidTheme || '',
        look: node.dataset.mermaidLook || '',
        layout: node.dataset.mermaidLayout || '',
      }, idPrefix));
    });
    return Promise.all(waits);
  }

  return { render, wire };
})();
