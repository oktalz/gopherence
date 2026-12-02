// Tiny inline-markdown subset matching the server's render/markdown.go dialect.
// Shared by the editor (table cells, link text) and the presenter window
// (slide notes). Single source of truth on the client.
//
// Exposed as Slides.md.render(s) -> string of HTML. Behaviour is identical to
// the previous in-editor inlineMd; do not silently "improve" it without
// updating the server-side renderer in lockstep.

(function (global) {
  // URL scheme allowlists — client mirror of render/url.go (keep in sync).
  // Escaping stops attribute breakout but not scheme abuse: a `javascript:`
  // href executes in this origin on click. Chars <= 0x20 are stripped before
  // sniffing (browsers ignore tab/CR/LF anywhere in a URL), and '/', '?' or
  // '#' before the first ':' means relative — same-origin, safe.
  function urlScheme(raw) {
    let s = '';
    for (const ch of String(raw)) if (ch.charCodeAt(0) > 0x20) s += ch;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (c === ':') return s.slice(0, i).toLowerCase();
      if (c === '/' || c === '?' || c === '#') return '';
    }
    return '';
  }
  function safeLinkURL(raw) {
    switch (urlScheme(raw)) {
      case '': case 'http': case 'https': case 'mailto': case 'tel': return raw;
    }
    return '#';
  }
  function safeImageURL(raw) {
    const sc = urlScheme(raw);
    if (sc === '' || sc === 'http' || sc === 'https') return raw;
    if (sc === 'data') {
      let s = '';
      for (const ch of String(raw)) if (ch.charCodeAt(0) > 0x20) s += ch;
      if (s.toLowerCase().startsWith('data:image/')) return raw;
    }
    return '';
  }
  function safeFrameURL(raw) {
    switch (urlScheme(raw)) {
      case '': case 'http': case 'https': return raw;
    }
    return '';
  }

  // CSS-drawn task-list checkbox. A native <input type=checkbox disabled>
  // ignores accent-color (browsers force the disabled-gray style), so we draw
  // the box ourselves: a 1em square that inherits color via currentColor and a
  // U+1F5D9 CANCELLATION X glyph when checked. Sized in em so it scales with
  // the font. Must stay byte-identical to taskBox() in render/markdown.go.
  function taskBoxJS(checked) {
    // The box is itself the flex centering context; the glyph is a bare child
    // (no positioned inner span), so flex centers it exactly. line-height:1 and
    // a 0.85em glyph keep the X clear of the border.
    const box = 'display:inline-flex; align-items:center; justify-content:center;'
      + ' box-sizing:border-box; width:1em; height:1em; line-height:1;'
      + ' font-size:0.85em; vertical-align:-0.05em; margin-right:0.4em; flex:none;'
      + ' text-indent:0; overflow:hidden;'
      + ' border:0.12em solid currentColor; border-radius:0.18em;';
    // Emoji glyphs carry descender padding, so the X reads slightly low; nudge
    // it up. Horizontal centering stays with flex.
    const tick = 'position:relative; top:-0.12em;';
    return `<span style="${box}">${checked ? `<span style="${tick}">🗙</span>` : ''}</span>`;
  }

  function inlineMd(s) {
    const lines = String(s).split('\n');
    let htmlOut = '';

    let inUl = false, inOl = false, inTable = false, inBlockquote = false;

    const closeBlocks = () => {
      if (inUl) { htmlOut += '</ul>'; inUl = false; }
      if (inOl) { htmlOut += '</ol>'; inOl = false; }
      if (inTable) { htmlOut += '</tbody></table>'; inTable = false; }
      if (inBlockquote) { htmlOut += '</blockquote>'; inBlockquote = false; }
    };

    const reHR = /^(\-{3,}|\*{3,}|_{3,})\s*$/;
    const reHeading = /^(#{1,6})\s+(.*)$/;
    const reBlockquote = /^>\s?(.*)$/;
    const reTaskUl = /^(\s*)([-*+])\s+\[([ xX])\]\s+(.*)$/;
    const reUl = /^(\s*)([-*+])\s+(.*)$/;
    const reOl = /^(\s*)\d+\.\s+(.*)$/;
    const reTableSep = /^\|?(?:\s*:?-+:?\s*\|)+\s*:?-+:?\s*\|?$/;

    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];

      if (reHR.test(line)) {
        closeBlocks(); htmlOut += '<hr style="margin: 8px 0;" />'; continue;
      }

      let m = line.match(reHeading);
      if (m) {
        closeBlocks();
        const level = m[1].length;
        htmlOut += `<h${level} style="margin:0;">${renderInlineJS(m[2])}</h${level}>`;
        continue;
      }

      m = line.match(reBlockquote);
      if (m) {
        if (!inBlockquote) { closeBlocks(); htmlOut += '<blockquote style="margin:0; padding-left:12px; border-left:4px solid #ccc;">'; inBlockquote = true; }
        htmlOut += renderInlineJS(m[1]) + '<br>';
        continue;
      }

      if (line.includes('|')) {
        if (i + 1 < lines.length && reTableSep.test(lines[i+1])) {
          closeBlocks();
          htmlOut += '<table style="border-collapse:collapse; margin:0;"><thead><tr>';
          const cols = line.replace(/(^\||\|$)/g, '').split('|');
          for (const col of cols) {
            htmlOut += `<th style="border:1px solid #ccc; padding:4px 8px;">${renderInlineJS(col.trim())}</th>`;
          }
          htmlOut += '</tr></thead><tbody>';
          inTable = true;
          i++;
          continue;
        } else if (inTable) {
          htmlOut += '<tr>';
          const cols = line.replace(/(^\||\|$)/g, '').split('|');
          for (const col of cols) {
            htmlOut += `<td style="border:1px solid #ccc; padding:4px 8px;">${renderInlineJS(col.trim())}</td>`;
          }
          htmlOut += '</tr>';
          continue;
        }
      }

      m = line.match(reTaskUl);
      if (m) {
        if (!inUl) { closeBlocks(); htmlOut += '<ul style="margin:0; padding:0;">'; inUl = true; }
        const spaces = m[1].length;
        let padStr = '48px';
        if (spaces >= 4) { padStr = '144px'; }
        else if (spaces >= 2) { padStr = '96px'; }
        const isChecked = (m[3].toLowerCase() === 'x');
        htmlOut += `<li style="margin-left:${padStr}; list-style-type:none; padding-left:1.6em; text-indent:-1.6em;">${taskBoxJS(isChecked)} ${renderInlineJS(m[4])}</li>`;
        continue;
      }

      m = line.match(reUl);
      if (m) {
        if (!inUl) { closeBlocks(); htmlOut += '<ul style="margin:0; padding:0;">'; inUl = true; }
        const spaces = m[1].length;
        let padStr = '48px';
        let style = 'disc';
        if (spaces >= 4) { padStr = '96px'; style = 'square'; }
        else if (spaces >= 2) { padStr = '72px'; style = 'circle'; }
        // Outside marker so wrapped lines align with the first line (an
        // inside marker's width is font-dependent, so a fixed text-indent
        // never matched it). The extra 1.1em of margin keeps the marker
        // inside the element box, where overflow:hidden can't clip it.
        htmlOut += `<li style="margin-left:calc(${padStr} + 1.1em); list-style-type:${style}; list-style-position:outside;">${renderInlineJS(m[3])}</li>`;
        continue;
      }

      m = line.match(reOl);
      if (m) {
        if (!inOl) { closeBlocks(); htmlOut += '<ol style="margin:0; padding:0;">'; inOl = true; }
        const spaces = m[1].length;
        let padStr = '48px';
        let style = 'decimal';
        if (spaces >= 4) { padStr = '96px'; style = 'lower-roman'; }
        else if (spaces >= 2) { padStr = '72px'; style = 'lower-alpha'; }
        htmlOut += `<li style="margin-left:${padStr}; list-style-type:${style}; list-style-position:outside;">${renderInlineJS(m[2])}</li>`;
        continue;
      }

      closeBlocks();
      if (line.trim() === '') {
        if (i < lines.length - 1) {
          htmlOut += '<br>';
        }
      } else {
        htmlOut += renderInlineJS(line);
        if (i < lines.length - 1) {
          htmlOut += '<br>';
        }
      }
    }
    closeBlocks();
    return htmlOut;
  }

  // escHtml: tiny &/</>/"-only HTML escaper. Shared by the inline parser
  // and the math-segment serializer so the same byte sequence ends up in
  // every text-encoded slot.
  function escHtml(s) {
    return String(s).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
  }

  function renderInlineJS(s) {
    // Mirror render/markdown.go: order is escape → code → math → html-
    // escape → other markdown → restore. Each pass opacifies content so
    // the next pass can't touch it.
    let counter = 0;
    const escapedTokens = {};
    const codeTokens = {};
    const mathTokens = {};
    const nextKey = (p) => `@@${p}${++counter}@@`;

    // Backslash escapes (now includes \$ so authors can write a literal
    // dollar without triggering math extraction).
    s = s.replace(/\\([\\`*_{}\[\]()#+\-.!|~$])/g, (_, p1) => {
      const k = nextKey('ESC');
      escapedTokens[k] = p1;
      return k;
    });

    // Code spans next so $..$ inside backticks stays literal.
    s = s.replace(/`(.*?)`/g, (_, p1) => {
      const k = nextKey('CODE');
      codeTokens[k] = p1;
      return k;
    });

    // Math: display first ($$...$$), then inline ($...$). Inline rule
    // matches Pandoc — non-whitespace adjacent to both delimiters so
    // "Cost is $5 each" doesn't get parsed as math.
    s = s.replace(/\$\$([^\n]+?)\$\$/g, (_, p1) => {
      const k = nextKey('MATH');
      mathTokens[k] = { tex: p1, displayMode: true };
      return k;
    });
    s = s.replace(/\$([^\s$\n][^$\n]*?[^\s$\n]|[^\s$\n])\$/g, (_, p1) => {
      const k = nextKey('MATH');
      mathTokens[k] = { tex: p1, displayMode: false };
      return k;
    });

    s = escHtml(s);

    // Scheme-allowlist the author URL — mirrors render/markdown.go.
    s = s.replace(/!\[(.*?)\]\((.*?)\)/g, (_, alt, url) => `<img alt="${alt}" src="${safeImageURL(url)}" />`);
    s = s.replace(/\[(.*?)\]\((.*?)\)/g, (_, text, url) => `<a href="${safeLinkURL(url)}" target="_blank" rel="noopener noreferrer">${text}</a>`);
    s = s.replace(/<(https?:\/\/.*?)>/g, '<a href="$1" target="_blank" rel="noopener noreferrer">$1</a>');

    s = s.replace(/\*\*\*(.*?)\*\*\*/g, '<strong><em>$1</em></strong>');
    s = s.replace(/___(.*?)___/g, '<strong><em>$1</em></strong>');
    s = s.replace(/\*\*(.*?)\*\*/g, '<strong>$1</strong>');
    s = s.replace(/__(.*?)__/g, '<strong>$1</strong>');
    s = s.replace(/\*(.*?)\*/g, '<em>$1</em>');
    s = s.replace(/_(.*?)_/g, '<em>$1</em>');
    s = s.replace(/~~(.*?)~~/g, '<del>$1</del>');
    s = s.replace(/==(.*?)==/g, '<mark>$1</mark>');

    // Restore: escapes → literal char, code → <code>, math → <span class="el-math-inline">
    for (const [k, v] of Object.entries(escapedTokens)) {
      const escK = escHtml(k);
      const escV = escHtml(v);
      s = s.split(escK).join(escV);
      s = s.split(k).join(escV);
    }
    for (const [k, v] of Object.entries(codeTokens)) {
      s = s.split(k).join('<code>' + escHtml(v) + '</code>');
    }
    for (const [k, m] of Object.entries(mathTokens)) {
      const disp = m.displayMode ? '1' : '0';
      s = s.split(k).join(`<span class="el-math-inline" data-display-mode="${disp}">${escHtml(m.tex)}</span>`);
    }
    return s;
  }

  global.Slides = global.Slides || {};
  global.Slides.md = {
    render: inlineMd,
    renderInline: renderInlineJS,
    safeLinkURL,
    safeImageURL,
    safeFrameURL,
  };
  // Back-compat: editor.js still references inlineMd / renderInlineJS as
  // free functions in many places.
  global.inlineMd = inlineMd;
  global.renderInlineJS = renderInlineJS;
})(window);
