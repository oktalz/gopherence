// Tiny inline-markdown subset matching the server's render/markdown.go dialect.
// Shared by the editor (table cells, link text) and the presenter window
// (slide notes). Single source of truth on the client.
//
// Exposed as Slides.md.render(s) -> string of HTML. Behaviour is identical to
// the previous in-editor inlineMd; do not silently "improve" it without
// updating the server-side renderer in lockstep.

(function (global) {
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
        let padStr = '24px';
        if (spaces >= 4) { padStr = '72px'; }
        else if (spaces >= 2) { padStr = '48px'; }
        const checked = (m[3].toLowerCase() === 'x') ? ' checked="checked"' : '';
        htmlOut += `<li style="margin-left:${padStr}; list-style-type:none; padding-left:1.6em; text-indent:-1.6em;"><input type="checkbox" disabled${checked} style="width:1em; height:1em; vertical-align:-0.15em; margin-right:0.4em;"> ${renderInlineJS(m[4])}</li>`;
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
        htmlOut += `<li style="margin-left:${padStr}; list-style-type:${style}; list-style-position:outside;">${renderInlineJS(m[3])}</li>`;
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

  function renderInlineJS(s) {
    let counter = 0;
    const escapedTokens = {};
    s = s.replace(/\\([\\`*_{}\[\]()#+\-.!|~])/g, (_, p1) => {
      counter++;
      const key = `@@ESC${counter}@@`;
      escapedTokens[key] = p1;
      return key;
    });

    s = String(s).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));

    s = s.replace(/`(.*?)`/g, '<code>$1</code>');
    s = s.replace(/!\[(.*?)\]\((.*?)\)/g, '<img alt="$1" src="$2" />');
    s = s.replace(/\[(.*?)\]\((.*?)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
    s = s.replace(/<(https?:\/\/.*?)>/g, '<a href="$1" target="_blank" rel="noopener noreferrer">$1</a>');

    s = s.replace(/\*\*\*(.*?)\*\*\*/g, '<strong><em>$1</em></strong>');
    s = s.replace(/___(.*?)___/g, '<strong><em>$1</em></strong>');
    s = s.replace(/\*\*(.*?)\*\*/g, '<strong>$1</strong>');
    s = s.replace(/__(.*?)__/g, '<strong>$1</strong>');
    s = s.replace(/\*(.*?)\*/g, '<em>$1</em>');
    s = s.replace(/_(.*?)_/g, '<em>$1</em>');
    s = s.replace(/~~(.*?)~~/g, '<del>$1</del>');

    for (const [k, v] of Object.entries(escapedTokens)) {
      const escK = String(k).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
      const escV = String(v).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
      s = s.split(escK).join(escV);
      s = s.split(k).join(escV);
    }
    return s;
  }

  global.Slides = global.Slides || {};
  global.Slides.md = { render: inlineMd, renderInline: renderInlineJS };
  // Back-compat: editor.js still references inlineMd / renderInlineJS as
  // free functions in many places.
  global.inlineMd = inlineMd;
  global.renderInlineJS = renderInlineJS;
})(window);
