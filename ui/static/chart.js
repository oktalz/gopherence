// chart.js — SVG renderer for the "chart" element type.
//
// Public surface (exposed on window.Slides.chart):
//   renderChart(content, width, height, theme) -> svgString
//   renderChartsIn(rootNode)                    -> walks .el-chart placeholders
//                                                  and replaces inner SVG.
//
// No build step, no imports — single self-contained file.
//
// Supported chart types in v1: bar, line. Other declared types
// (pie, doughnut, area, scatter) render as a "type not yet supported"
// placeholder so authors can still pick them in the inspector without the
// canvas going blank.

(function () {
  'use strict';

  // ---- Defaults --------------------------------------------------------

  // 8-color palette tuned for slides (decent on light + dark backgrounds).
  const DEFAULT_PALETTE = [
    '#3366ff', '#ee7733', '#33b87a', '#cc3366',
    '#9933cc', '#aabb33', '#33aacc', '#ee44aa',
  ];

  // Default to the embedded text font (Inter) rather than system-ui: chart text
  // renders as SVG and must match between the viewer and the headless PDF/PNG
  // export, which has no system-ui/Segoe UI. The emoji fallback is appended to
  // the resolved family in resolveTheme so emoji in labels render in export too.
  const DEFAULT_FONT_FAMILY = '"Inter", -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif';
  const DEFAULT_FONT_SIZE = 48;       // px, used as the base; titles scale up.
  const DEFAULT_TEXT_COLOR = '#222';
  const DEFAULT_AXIS_COLOR = '#666';
  const DEFAULT_GRID_COLOR = '#e6e6e6';

  // ---- Public entry points --------------------------------------------

  function renderChart(content, width, height, theme) {
    width = Math.max(60, Math.round(width || 600));
    height = Math.max(60, Math.round(height || 400));
    const c = content || {};
    const t = resolveTheme(c, theme);

    if (!Array.isArray(c.series) || c.series.length === 0) {
      return placeholderSVG(width, height, 'No data', t);
    }

    try {
      switch (c.type) {
        case 'bar':      return renderBar(c, width, height, t);
        case 'line':     return renderLine(c, width, height, t);
        case 'area':     return renderArea(c, width, height, t);
        case 'scatter':  return renderScatter(c, width, height, t);
        case 'pie':      return renderPie(c, width, height, t, false);
        case 'doughnut': return renderPie(c, width, height, t, true);
        default:
          return placeholderSVG(width, height,
            'Unknown chart type "' + (c.type || '') + '"', t);
      }
    } catch (err) {
      return placeholderSVG(width, height,
        'Chart error: ' + (err && err.message || err), t);
    }
  }

  // Walk a DOM subtree, find every .el-chart placeholder, and inject SVG
  // into its inner .el-chart-render div. Idempotent (re-running won't
  // duplicate work, but will re-render — safe for live editing).
  function renderChartsIn(root, theme) {
    if (!root || !root.querySelectorAll) return;
    const nodes = root.querySelectorAll('.el-chart');
    nodes.forEach(node => renderChartNode(node, theme));
  }

  function renderChartNode(node, theme) {
    let host = node.querySelector('.el-chart-render');
    if (!host) {
      host = document.createElement('div');
      host.className = 'el-chart-render';
      host.style.cssText = 'width:100%;height:100%;display:block;overflow:hidden;pointer-events:none;';
      node.appendChild(host);
    }
    const raw = node.getAttribute('data-chart') || '';
    let content;
    try { content = JSON.parse(raw); }
    catch (e) {
      host.innerHTML = '';
      host.textContent = 'Chart JSON error: ' + e.message;
      host.style.color = '#c00';
      host.style.whiteSpace = 'pre-wrap';
      return;
    }
    // Pick the box size in this priority. We want the *content-box* size
    // (inner area, padding excluded) since the SVG fills the .el-chart-render
    // host which is width/height:100% inside the padded, border-box parent.
    //  1. inline style="width:..px; height:..px;" minus inline padding —
    //     set by the Go renderer and present even when the node is
    //     display:none (e.g. the viewer's inactive scaler before transition).
    //  2. host.clientWidth/Height — content area when laid out.
    //  3. node.clientWidth/Height — same, from the outer node.
    //  4. getBoundingClientRect — last resort.
    //  5. 600x400 fallback so the chart still renders something.
    const sw = pxFromStyle(node.style.width);
    const sh = pxFromStyle(node.style.height);
    const padX = pxFromStyle(node.style.paddingLeft) + pxFromStyle(node.style.paddingRight);
    const padY = pxFromStyle(node.style.paddingTop) + pxFromStyle(node.style.paddingBottom);
    const innerSW = sw ? Math.max(0, sw - padX) : 0;
    const innerSH = sh ? Math.max(0, sh - padY) : 0;
    const rect = (innerSW && innerSH) ? null : node.getBoundingClientRect();
    const w = innerSW || host.clientWidth || node.clientWidth || (rect && rect.width) || 600;
    const h = innerSH || host.clientHeight || node.clientHeight || (rect && rect.height) || 400;
    host.innerHTML = renderChart(content, w, h, theme);
  }

  function pxFromStyle(s) {
    if (!s || typeof s !== 'string') return 0;
    const m = s.match(/^([\d.]+)px$/);
    return m ? parseFloat(m[1]) : 0;
  }

  // ---- Layout helpers --------------------------------------------------

  function resolveTheme(content, deckTheme) {
    const style = (content && content.style) || {};
    const t = deckTheme || {};
    const fontSizeRaw = style.fontSize || t.chartFontSize || t.fontSize;
    const fontSize = parsePx(fontSizeRaw, DEFAULT_FONT_SIZE);
    return {
      palette: style.palette && style.palette.length ? style.palette
              : (t.chartPalette && t.chartPalette.length ? t.chartPalette : DEFAULT_PALETTE),
      // Append the embedded color-emoji face so emoji in labels/titles render
      // in the headless export (which has no OS emoji font), same as text.
      fontFamily: (style.fontFamily || t.fontFamily || DEFAULT_FONT_FAMILY) + ', "Noto Color Emoji"',
      fontSize,
      color: style.color || t.color || DEFAULT_TEXT_COLOR,
      axisColor: DEFAULT_AXIS_COLOR,
      gridColor: DEFAULT_GRID_COLOR,
      background: style.background || '',
    };
  }

  function parsePx(s, fallback) {
    if (typeof s === 'number' && isFinite(s)) return s;
    if (typeof s === 'string') {
      const m = s.match(/^([\d.]+)/);
      if (m) {
        const n = parseFloat(m[1]);
        if (isFinite(n)) return n;
      }
    }
    return fallback;
  }

  // computeLayout returns pixel rects for the structural areas of a chart
  // with axes (bar / line / area / scatter). Pie variants have their own
  // layout when added.
  //
  // yTickLabels (optional): array of formatted Y-tick strings. When provided,
  // the left gutter is sized to the actual longest label rather than a guess.
  // xTickLabels (optional): array of category strings. Used to widen the X
  // gutter when labels are long.
  function computeLayout(content, width, height, theme, yTickLabels, xTickLabels) {
    // SVG glyphs at the configured font-size — average glyph width ~0.55em
    // for system-ui-ish fonts, with a floor so single-char labels still get
    // breathing room.
    const charW = Math.max(6, theme.fontSize * 0.55);
    const lineH = Math.round(theme.fontSize * 1.25);
    // The topmost Y tick label is drawn at plot.y with dominant-baseline:
    // middle, so its top edge is ~lineH/2 above plot.y. Reserve at least
    // that much above the plot so the glyph isn't clipped, even when there
    // is no title.
    const padTop = Math.max(16, Math.round(lineH / 2) + 4);
    const padRight = Math.max(16, Math.round(charW * 1.5));
    const padBottomBase = 16;
    const padLeftBase = 8;

    let titleH = 0;
    if (content.title) titleH += Math.round(theme.fontSize * 1.6) + 6;
    if (content.subtitle) titleH += Math.round(theme.fontSize * 1.1) + 4;

    // Legend: only when there's >1 series OR the author explicitly turned it on.
    const showLegend = legendShouldShow(content);
    const legendPos = (content.legend && content.legend.position) || 'bottom';
    const legendBoxH = showLegend ? lineH + 6 : 0;

    // Y axis label (rotated, drawn outside the tick column).
    const yLabelSpace = content.yAxis && content.yAxis.label ? lineH + 6 : 0;
    // Width of the widest Y tick label, plus a small padding from the axis.
    let widestYTick = 3; // "0" minimum
    if (yTickLabels && yTickLabels.length) {
      for (const s of yTickLabels) {
        if (s && s.length > widestYTick) widestYTick = s.length;
      }
    } else {
      widestYTick = 5; // pre-pass fallback
    }
    const yTickSpace = Math.round(widestYTick * charW) + 12;

    // X axis: leave room for category labels (one line of text) plus the
    // optional axis label below them. If any category label is long enough
    // that two adjacent labels would overlap, allocate a second line of
    // height — that's still better than truncation, and renderBar/Line will
    // wrap onto a 2nd line via tspan when we get to that polish pass.
    const longestX = xTickLabels && xTickLabels.length
      ? xTickLabels.reduce((m, s) => Math.max(m, (s || '').length), 0)
      : 0;
    const xLabelSpace = content.xAxis && content.xAxis.label ? lineH + 6 : 0;
    const xTickLines = longestX > 6 ? 2 : 1;
    const xTickSpace = lineH * xTickLines + 8;

    const plotLeft = padLeftBase + yLabelSpace + yTickSpace;
    const plotTop = padTop + titleH;
    const plotRight = width - padRight;
    const legendBelow = legendPos === 'bottom' && showLegend ? legendBoxH : 0;
    const legendAbove = legendPos === 'top' && showLegend ? legendBoxH : 0;
    const plotBottom = height - padBottomBase - xTickSpace - xLabelSpace - legendBelow;

    return {
      title:    { x: padLeftBase, y: padTop, w: width - padLeftBase - padRight, h: titleH },
      legend:   { x: padLeftBase, y: legendBelow > 0 ? plotBottom + xTickSpace + xLabelSpace + 4
                                                    : (legendAbove > 0 ? padTop + titleH : 0),
                  w: width - padLeftBase - padRight,
                  h: legendBoxH, position: legendPos, show: showLegend },
      yAxis:    { x: padLeftBase, y: plotTop + legendAbove, w: yLabelSpace + yTickSpace, h: plotBottom - plotTop - legendAbove },
      xAxis:    { x: plotLeft, y: plotBottom, w: plotRight - plotLeft, h: xTickSpace + xLabelSpace },
      plot:     { x: plotLeft, y: plotTop + legendAbove, w: plotRight - plotLeft, h: plotBottom - plotTop - legendAbove },
    };
  }

  function legendShouldShow(content) {
    if (content.legend && typeof content.legend.show === 'boolean') return content.legend.show;
    return Array.isArray(content.series) && content.series.length > 1;
  }

  // niceTicks: Wilkinson-flavored "nice number" tick selection.
  // Returns { min, max, step, ticks: [n0, n1, …] }, with min <= dataMin
  // and max >= dataMax, stepped by powers of 10 × {1, 2, 2.5, 5}.
  function niceTicks(dataMin, dataMax, target) {
    if (!isFinite(dataMin) || !isFinite(dataMax)) {
      return { min: 0, max: 1, step: 1, ticks: [0, 1] };
    }
    if (dataMin === dataMax) {
      const v = dataMin;
      if (v === 0) return { min: 0, max: 1, step: 0.5, ticks: [0, 0.5, 1] };
      const span = Math.abs(v) * 0.5;
      dataMin = v - span;
      dataMax = v + span;
    }
    target = target || 5;
    const range = niceNum(dataMax - dataMin, false);
    const step = niceNum(range / (target - 1), true);
    const min = Math.floor(dataMin / step) * step;
    const max = Math.ceil(dataMax / step) * step;
    const ticks = [];
    // Use round-step accumulator to avoid floating drift.
    for (let v = min; v <= max + step / 2; v += step) {
      ticks.push(roundForStep(v, step));
    }
    return { min, max, step, ticks };
  }

  function niceNum(range, round) {
    if (range <= 0) return 1;
    const exp = Math.floor(Math.log10(range));
    const f = range / Math.pow(10, exp);
    let nf;
    if (round) {
      if (f < 1.5) nf = 1;
      else if (f < 3) nf = 2;
      else if (f < 7) nf = 5;
      else nf = 10;
    } else {
      if (f <= 1) nf = 1;
      else if (f <= 2) nf = 2;
      else if (f <= 5) nf = 5;
      else nf = 10;
    }
    return nf * Math.pow(10, exp);
  }

  function roundForStep(v, step) {
    // Number of decimal places we need to keep based on step.
    const dec = step >= 1 ? 0 : Math.min(10, -Math.floor(Math.log10(step)));
    const k = Math.pow(10, dec);
    return Math.round(v * k) / k;
  }

  function buildLinearScale(domainMin, domainMax, rangeMin, rangeMax) {
    const dSpan = (domainMax - domainMin) || 1;
    const rSpan = (rangeMax - rangeMin);
    return v => rangeMin + ((v - domainMin) / dSpan) * rSpan;
  }

  function formatNumber(v, fmt) {
    if (!isFinite(v)) return '';
    switch (fmt) {
      case '%':  return (v * 100).toFixed(absDecimals(v * 100, 1)) + '%';
      case '$':  return '$' + addThousands(v.toFixed(absDecimals(v, 2)));
      case 'k': {
        if (Math.abs(v) >= 1e6) return (v / 1e6).toFixed(1) + 'M';
        if (Math.abs(v) >= 1e3) return (v / 1e3).toFixed(1) + 'k';
        return String(v);
      }
      case 'M': {
        if (Math.abs(v) >= 1e9) return (v / 1e9).toFixed(1) + 'B';
        if (Math.abs(v) >= 1e6) return (v / 1e6).toFixed(1) + 'M';
        if (Math.abs(v) >= 1e3) return (v / 1e3).toFixed(0) + 'k';
        return String(v);
      }
      default:
        if (Math.abs(v) >= 1000 || (v % 1 !== 0)) {
          return addThousands(v.toFixed(absDecimals(v, 2)));
        }
        return String(v);
    }
  }

  function absDecimals(v, max) {
    if (Math.abs(v) >= 100) return 0;
    if (Math.abs(v) >= 10) return Math.min(1, max);
    return Math.min(2, max);
  }

  function addThousands(s) {
    const parts = String(s).split('.');
    parts[0] = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ',');
    return parts.join('.');
  }

  // ---- SVG primitives --------------------------------------------------

  function svgEscape(s) {
    return String(s == null ? '' : s)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function svgRoot(width, height, theme, body) {
    const bg = theme.background ? `<rect x="0" y="0" width="${width}" height="${height}" fill="${svgEscape(theme.background)}"/>` : '';
    return `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" `
         + `viewBox="0 0 ${width} ${height}" `
         + `style="font-family:${svgEscape(theme.fontFamily)};font-size:${theme.fontSize}px;color:${svgEscape(theme.color)};display:block;">`
         + bg + body + `</svg>`;
  }

  function svgText(x, y, str, attrs) {
    let a = '';
    if (attrs) {
      for (const k in attrs) if (attrs[k] !== undefined && attrs[k] !== null && attrs[k] !== '') {
        a += ` ${k}="${svgEscape(attrs[k])}"`;
      }
    }
    return `<text x="${x}" y="${y}"${a}>${svgEscape(str)}</text>`;
  }

  function placeholderSVG(width, height, msg, theme) {
    return svgRoot(width, height, theme,
      `<rect x="0.5" y="0.5" width="${width - 1}" height="${height - 1}" fill="none" stroke="${theme.gridColor}" stroke-dasharray="4 3"/>`
      + svgText(width / 2, height / 2, msg, {
          'text-anchor': 'middle', 'dominant-baseline': 'middle',
          fill: theme.color,
        })
    );
  }

  // ---- Title, axes, legend (shared between bar / line) ----------------

  function drawTitleSubtitle(content, layout, theme) {
    let s = '';
    if (content.title) {
      const y = layout.title.y + Math.round(theme.fontSize * 1.4);
      s += svgText(layout.title.x + layout.title.w / 2, y, content.title, {
        'text-anchor': 'middle', fill: theme.color,
        'font-size': Math.round(theme.fontSize * 1.5),
        'font-weight': 700,
      });
    }
    if (content.subtitle) {
      const y = layout.title.y + Math.round(theme.fontSize * 1.4)
              + (content.title ? Math.round(theme.fontSize * 1.2) : 0);
      s += svgText(layout.title.x + layout.title.w / 2, y, content.subtitle, {
        'text-anchor': 'middle', fill: theme.color,
        'font-size': Math.round(theme.fontSize * 1.05),
        opacity: 0.75,
      });
    }
    return s;
  }

  function drawYAxis(content, layout, ticks, yScale, theme) {
    let s = '';
    const ax = (content.yAxis || {});
    const gridOn = !!ax.grid;
    const fmt = ax.format || '';

    // Grid + tick labels
    for (const v of ticks.ticks) {
      const y = yScale(v);
      if (gridOn) {
        s += `<line x1="${layout.plot.x}" y1="${y}" x2="${layout.plot.x + layout.plot.w}" y2="${y}" stroke="${theme.gridColor}" stroke-width="1"/>`;
      }
      // Tick text aligned right of the plot's left edge.
      s += svgText(layout.plot.x - 6, y, formatNumber(v, fmt), {
        'text-anchor': 'end', 'dominant-baseline': 'middle',
        fill: theme.axisColor, 'font-size': theme.fontSize,
      });
    }
    // Axis line
    s += `<line x1="${layout.plot.x}" y1="${layout.plot.y}" x2="${layout.plot.x}" y2="${layout.plot.y + layout.plot.h}" stroke="${theme.axisColor}" stroke-width="1"/>`;
    // Axis label (rotated, centered along the axis)
    if (ax.label) {
      const cx = layout.yAxis.x + theme.fontSize * 0.8;
      const cy = layout.plot.y + layout.plot.h / 2;
      s += `<text x="${cx}" y="${cy}" text-anchor="middle" fill="${theme.color}" font-size="${theme.fontSize}" transform="rotate(-90 ${cx} ${cy})">${svgEscape(ax.label)}</text>`;
    }
    return s;
  }

  function drawXAxisCategorical(content, layout, slotCenters, theme) {
    let s = '';
    const ax = (content.xAxis || {});
    const cats = content.categories || [];
    s += `<line x1="${layout.plot.x}" y1="${layout.plot.y + layout.plot.h}" x2="${layout.plot.x + layout.plot.w}" y2="${layout.plot.y + layout.plot.h}" stroke="${theme.axisColor}" stroke-width="1"/>`;

    // Position the tick label baseline ~80% of a line-height below the axis,
    // matching the room reserved by computeLayout(). 'hanging' baseline puts
    // the top of the glyph at this Y, leaving the descender clear of the
    // reserved gutter.
    const lineH = Math.round(theme.fontSize * 1.25);
    const tickY = layout.plot.y + layout.plot.h + Math.round(lineH * 0.25);
    for (let i = 0; i < cats.length; i++) {
      const cx = slotCenters[i];
      // Vertical grid (categorical chart): off by default; only honored if grid: true.
      if (ax.grid) {
        s += `<line x1="${cx}" y1="${layout.plot.y}" x2="${cx}" y2="${layout.plot.y + layout.plot.h}" stroke="${theme.gridColor}" stroke-width="1"/>`;
      }
      // Tiny tick mark
      s += `<line x1="${cx}" y1="${layout.plot.y + layout.plot.h}" x2="${cx}" y2="${layout.plot.y + layout.plot.h + 4}" stroke="${theme.axisColor}" stroke-width="1"/>`;
      s += svgText(cx, tickY, cats[i], {
        'text-anchor': 'middle', 'dominant-baseline': 'hanging',
        fill: theme.axisColor, 'font-size': theme.fontSize,
      });
    }
    if (ax.label) {
      // Sits one line below the tick row (which itself takes ~1 lineH or 2 lineH).
      const cx = layout.plot.x + layout.plot.w / 2;
      const cy = layout.plot.y + layout.plot.h + lineH + Math.round(lineH * 0.85);
      s += svgText(cx, cy, ax.label, {
        'text-anchor': 'middle', fill: theme.color,
        'font-size': theme.fontSize,
      });
    }
    return s;
  }

  function drawLegend(content, layout, theme) {
    if (!layout.legend.show) return '';
    const series = content.series || [];
    const swatch = Math.round(theme.fontSize * 0.9);
    const gap = 16;
    // Measure (estimate) and lay out left-to-right with wrapping.
    let s = '';
    let x = layout.legend.x;
    const y = layout.legend.y + Math.round(theme.fontSize * 1.1);
    for (let i = 0; i < series.length; i++) {
      const name = series[i].name || ('Series ' + (i + 1));
      const color = series[i].color || theme.palette[i % theme.palette.length];
      // Approximate width = swatch + 6 + name.length * (fontSize*0.6)
      const estW = swatch + 6 + name.length * theme.fontSize * 0.6;
      if (x !== layout.legend.x && x + estW > layout.legend.x + layout.legend.w) {
        // Out of room — give up rather than wrap (legend area is single-row by design).
        s += svgText(x, y, '…', { fill: theme.axisColor, 'font-size': theme.fontSize });
        return s;
      }
      s += `<rect x="${x}" y="${y - swatch + 2}" width="${swatch}" height="${swatch}" fill="${svgEscape(color)}"/>`;
      s += svgText(x + swatch + 6, y, name, {
        fill: theme.color, 'font-size': theme.fontSize, 'dominant-baseline': 'alphabetic',
      });
      x += estW + gap;
    }
    return s;
  }

  // ---- Data range helpers ---------------------------------------------

  function valuesRange(content) {
    let min = Infinity, max = -Infinity;
    for (const s of content.series || []) {
      for (const v of s.values || []) {
        if (typeof v !== 'number' || !isFinite(v)) continue;
        if (v < min) min = v;
        if (v > max) max = v;
      }
    }
    if (!isFinite(min) || !isFinite(max)) { min = 0; max = 1; }
    // Bar charts conventionally include 0.
    if (min > 0) min = 0;
    if (max < 0) max = 0;
    return { min, max };
  }

  function applyAxisOverrides(range, axis) {
    if (!axis) return range;
    const out = { min: range.min, max: range.max };
    if (typeof (axis.min === 'number') && axis.min !== null && axis.min !== undefined && isFinite(axis.min)) {
      out.min = axis.min;
    }
    if (axis.max !== null && axis.max !== undefined && isFinite(axis.max)) {
      out.max = axis.max;
    }
    return out;
  }

  // ---- BAR -------------------------------------------------------------

  function renderBar(content, width, height, theme) {
    const series = content.series || [];
    const cats = content.categories || (series[0] && series[0].values ? series[0].values.map((_, i) => 'C' + (i + 1)) : []);
    const dataRange = valuesRange(content);
    const axisRange = {
      min: (content.yAxis && content.yAxis.min !== undefined && content.yAxis.min !== null) ? content.yAxis.min : dataRange.min,
      max: (content.yAxis && content.yAxis.max !== undefined && content.yAxis.max !== null) ? content.yAxis.max : dataRange.max,
    };
    const ticks = niceTicks(axisRange.min, axisRange.max, 5);
    const yFmt = (content.yAxis && content.yAxis.format) || '';
    const yTickLabels = ticks.ticks.map(v => formatNumber(v, yFmt));
    const layout = computeLayout(content, width, height, theme, yTickLabels, cats);
    const yScale = buildLinearScale(ticks.min, ticks.max,
      layout.plot.y + layout.plot.h, layout.plot.y);

    const slotW = cats.length > 0 ? layout.plot.w / cats.length : layout.plot.w;
    const slotCenters = [];
    for (let i = 0; i < cats.length; i++) {
      slotCenters.push(layout.plot.x + slotW * (i + 0.5));
    }

    // Bar geometry — leave 20% padding between slots, split remaining among
    // series with a small inter-series gap.
    const slotInnerW = slotW * 0.8;
    const sCount = series.length || 1;
    const interGap = sCount > 1 ? 2 : 0;
    const barW = Math.max(1, (slotInnerW - interGap * (sCount - 1)) / sCount);
    const baselineY = yScale(0);

    let body = drawTitleSubtitle(content, layout, theme);
    body += drawYAxis(content, layout, ticks, yScale, theme);
    body += drawXAxisCategorical(content, layout, slotCenters, theme);

    for (let si = 0; si < sCount; si++) {
      const s = series[si];
      const color = s.color || theme.palette[si % theme.palette.length];
      const offsetWithinSlot = -slotInnerW / 2 + si * (barW + interGap);
      for (let i = 0; i < cats.length; i++) {
        const v = (s.values || [])[i];
        if (typeof v !== 'number' || !isFinite(v)) continue;
        const cx = slotCenters[i];
        const x = cx + offsetWithinSlot;
        const y = yScale(v);
        let top, h;
        if (v >= 0) { top = y; h = baselineY - y; }
        else        { top = baselineY; h = y - baselineY; }
        if (h < 0) h = 0;
        body += `<rect x="${x.toFixed(1)}" y="${top.toFixed(1)}" width="${barW.toFixed(1)}" height="${h.toFixed(1)}" fill="${svgEscape(color)}"/>`;
      }
    }
    body += drawLegend(content, layout, theme);
    return svgRoot(width, height, theme, body);
  }

  // ---- LINE ------------------------------------------------------------

  function renderLine(content, width, height, theme) {
    const series = content.series || [];
    const cats = content.categories || (series[0] && series[0].values ? series[0].values.map((_, i) => 'C' + (i + 1)) : []);
    const dataRange = valuesRangeNoZero(content);
    const axisRange = {
      min: (content.yAxis && content.yAxis.min !== undefined && content.yAxis.min !== null) ? content.yAxis.min : dataRange.min,
      max: (content.yAxis && content.yAxis.max !== undefined && content.yAxis.max !== null) ? content.yAxis.max : dataRange.max,
    };
    const ticks = niceTicks(axisRange.min, axisRange.max, 5);
    const yFmt = (content.yAxis && content.yAxis.format) || '';
    const yTickLabels = ticks.ticks.map(v => formatNumber(v, yFmt));
    const layout = computeLayout(content, width, height, theme, yTickLabels, cats);
    const yScale = buildLinearScale(ticks.min, ticks.max,
      layout.plot.y + layout.plot.h, layout.plot.y);

    const slotW = cats.length > 0 ? layout.plot.w / cats.length : layout.plot.w;
    const slotCenters = [];
    for (let i = 0; i < cats.length; i++) {
      slotCenters.push(layout.plot.x + slotW * (i + 0.5));
    }

    let body = drawTitleSubtitle(content, layout, theme);
    body += drawYAxis(content, layout, ticks, yScale, theme);
    body += drawXAxisCategorical(content, layout, slotCenters, theme);

    for (let si = 0; si < series.length; si++) {
      const s = series[si];
      const color = s.color || theme.palette[si % theme.palette.length];
      // Build path skipping NaN/missing values (split into sub-paths).
      let d = '';
      let inSeg = false;
      const points = [];
      for (let i = 0; i < cats.length; i++) {
        const v = (s.values || [])[i];
        if (typeof v !== 'number' || !isFinite(v)) {
          inSeg = false;
          continue;
        }
        const x = slotCenters[i];
        const y = yScale(v);
        points.push({ x, y });
        if (!inSeg) { d += `M ${x.toFixed(1)} ${y.toFixed(1)}`; inSeg = true; }
        else        { d += ` L ${x.toFixed(1)} ${y.toFixed(1)}`; }
      }
      if (d) {
        body += `<path d="${d}" fill="none" stroke="${svgEscape(color)}" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"/>`;
      }
      // Markers
      for (const p of points) {
        body += `<circle cx="${p.x.toFixed(1)}" cy="${p.y.toFixed(1)}" r="3.5" fill="${svgEscape(color)}"/>`;
      }
    }
    body += drawLegend(content, layout, theme);
    return svgRoot(width, height, theme, body);
  }

  // For line charts, don't force-include zero — the data range is what the
  // viewer cares about. Bar gets valuesRange (which forces zero baseline).
  function valuesRangeNoZero(content) {
    let min = Infinity, max = -Infinity;
    for (const s of content.series || []) {
      for (const v of s.values || []) {
        if (typeof v !== 'number' || !isFinite(v)) continue;
        if (v < min) min = v;
        if (v > max) max = v;
      }
    }
    if (!isFinite(min) || !isFinite(max)) { min = 0; max = 1; }
    return { min, max };
  }

  // ---- AREA ------------------------------------------------------------
  //
  // Same axis pipeline as line, but each series is drawn as a filled path
  // closed back along the zero baseline (or the visible bottom of the plot,
  // whichever is in range). Multi-series areas overlap with ~30% fill so
  // the lower series shows through; the line on top of each area is drawn
  // at full color. Stacked areas are deferred — see PLAN-charts.md C6.

  function renderArea(content, width, height, theme) {
    const series = content.series || [];
    const cats = content.categories || (series[0] && series[0].values ? series[0].values.map((_, i) => 'C' + (i + 1)) : []);
    // Area conventionally includes 0 in the Y range so the fill has a
    // meaningful baseline. valuesRange (used by bar) does this.
    const dataRange = valuesRange(content);
    const axisRange = {
      min: (content.yAxis && content.yAxis.min !== undefined && content.yAxis.min !== null) ? content.yAxis.min : dataRange.min,
      max: (content.yAxis && content.yAxis.max !== undefined && content.yAxis.max !== null) ? content.yAxis.max : dataRange.max,
    };
    const ticks = niceTicks(axisRange.min, axisRange.max, 5);
    const yFmt = (content.yAxis && content.yAxis.format) || '';
    const yTickLabels = ticks.ticks.map(v => formatNumber(v, yFmt));
    const layout = computeLayout(content, width, height, theme, yTickLabels, cats);
    const yScale = buildLinearScale(ticks.min, ticks.max,
      layout.plot.y + layout.plot.h, layout.plot.y);

    const slotW = cats.length > 0 ? layout.plot.w / cats.length : layout.plot.w;
    const slotCenters = [];
    for (let i = 0; i < cats.length; i++) {
      slotCenters.push(layout.plot.x + slotW * (i + 0.5));
    }

    let body = drawTitleSubtitle(content, layout, theme);
    body += drawYAxis(content, layout, ticks, yScale, theme);
    body += drawXAxisCategorical(content, layout, slotCenters, theme);

    // Baseline Y in the plot coords. Clamped so an axis that doesn't include
    // zero falls back to the bottom edge of the plot.
    const baselineY = (ticks.min <= 0 && ticks.max >= 0)
      ? yScale(0)
      : layout.plot.y + layout.plot.h;

    for (let si = 0; si < series.length; si++) {
      const s = series[si];
      const color = s.color || theme.palette[si % theme.palette.length];
      // Build a list of (x, y) points for the line top.
      const pts = [];
      for (let i = 0; i < cats.length; i++) {
        const v = (s.values || [])[i];
        if (typeof v !== 'number' || !isFinite(v)) continue;
        pts.push({ x: slotCenters[i], y: yScale(v) });
      }
      if (pts.length === 0) continue;

      // Fill: top path then close down to baseline.
      let fillD = `M ${pts[0].x.toFixed(1)} ${baselineY.toFixed(1)}`;
      for (const p of pts) fillD += ` L ${p.x.toFixed(1)} ${p.y.toFixed(1)}`;
      fillD += ` L ${pts[pts.length - 1].x.toFixed(1)} ${baselineY.toFixed(1)} Z`;
      body += `<path d="${fillD}" fill="${svgEscape(color)}" fill-opacity="0.3" stroke="none"/>`;

      // Stroke: top edge in full color.
      let lineD = `M ${pts[0].x.toFixed(1)} ${pts[0].y.toFixed(1)}`;
      for (let i = 1; i < pts.length; i++) lineD += ` L ${pts[i].x.toFixed(1)} ${pts[i].y.toFixed(1)}`;
      body += `<path d="${lineD}" fill="none" stroke="${svgEscape(color)}" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"/>`;
    }
    body += drawLegend(content, layout, theme);
    return svgRoot(width, height, theme, body);
  }

  // ---- SCATTER ---------------------------------------------------------
  //
  // X axis becomes linear (numeric) instead of categorical. Each series's
  // points are read from series.points, not values; categories are ignored.

  function renderScatter(content, width, height, theme) {
    const series = content.series || [];

    // Compute X and Y ranges across all series.
    let xMin = Infinity, xMax = -Infinity;
    let yMin = Infinity, yMax = -Infinity;
    let pointCount = 0;
    for (const s of series) {
      for (const p of s.points || []) {
        if (typeof p.x !== 'number' || !isFinite(p.x)) continue;
        if (typeof p.y !== 'number' || !isFinite(p.y)) continue;
        if (p.x < xMin) xMin = p.x;
        if (p.x > xMax) xMax = p.x;
        if (p.y < yMin) yMin = p.y;
        if (p.y > yMax) yMax = p.y;
        pointCount++;
      }
    }
    if (pointCount === 0) {
      const t = theme;
      return placeholderSVG(width, height, 'No points', t);
    }
    if (xMin === xMax) { xMin -= 1; xMax += 1; }
    if (yMin === yMax) { yMin -= 1; yMax += 1; }

    // Author overrides take precedence.
    const ax = content.xAxis || {};
    const ay = content.yAxis || {};
    if (ax.min !== undefined && ax.min !== null) xMin = ax.min;
    if (ax.max !== undefined && ax.max !== null) xMax = ax.max;
    if (ay.min !== undefined && ay.min !== null) yMin = ay.min;
    if (ay.max !== undefined && ay.max !== null) yMax = ay.max;

    const xTicks = niceTicks(xMin, xMax, 6);
    const yTicks = niceTicks(yMin, yMax, 5);
    const xFmt = ax.format || '';
    const yFmt = ay.format || '';
    const yTickLabels = yTicks.ticks.map(v => formatNumber(v, yFmt));
    const xTickLabels = xTicks.ticks.map(v => formatNumber(v, xFmt));
    const layout = computeLayout(content, width, height, theme, yTickLabels, xTickLabels);
    const xScale = buildLinearScale(xTicks.min, xTicks.max, layout.plot.x, layout.plot.x + layout.plot.w);
    const yScale = buildLinearScale(yTicks.min, yTicks.max, layout.plot.y + layout.plot.h, layout.plot.y);

    let body = drawTitleSubtitle(content, layout, theme);
    body += drawYAxis(content, layout, yTicks, yScale, theme);
    body += drawXAxisLinear(content, layout, xTicks, xScale, theme);

    const r = Math.max(3, Math.round(theme.fontSize * 0.18));
    for (let si = 0; si < series.length; si++) {
      const s = series[si];
      const color = s.color || theme.palette[si % theme.palette.length];
      for (const p of s.points || []) {
        if (typeof p.x !== 'number' || !isFinite(p.x)) continue;
        if (typeof p.y !== 'number' || !isFinite(p.y)) continue;
        const cx = xScale(p.x);
        const cy = yScale(p.y);
        body += `<circle cx="${cx.toFixed(1)}" cy="${cy.toFixed(1)}" r="${r}" fill="${svgEscape(color)}" fill-opacity="0.85" stroke="${svgEscape(color)}" stroke-width="1"/>`;
      }
    }
    body += drawLegend(content, layout, theme);
    return svgRoot(width, height, theme, body);
  }

  // drawXAxisLinear is the scatter equivalent of drawXAxisCategorical: ticks
  // come from a niceTicks pass, not from cats[].
  function drawXAxisLinear(content, layout, xTicks, xScale, theme) {
    let s = '';
    const ax = content.xAxis || {};
    const fmt = ax.format || '';
    const lineH = Math.round(theme.fontSize * 1.25);
    const tickY = layout.plot.y + layout.plot.h + Math.round(lineH * 0.25);

    s += `<line x1="${layout.plot.x}" y1="${layout.plot.y + layout.plot.h}" x2="${layout.plot.x + layout.plot.w}" y2="${layout.plot.y + layout.plot.h}" stroke="${theme.axisColor}" stroke-width="1"/>`;
    for (const v of xTicks.ticks) {
      const cx = xScale(v);
      if (ax.grid) {
        s += `<line x1="${cx}" y1="${layout.plot.y}" x2="${cx}" y2="${layout.plot.y + layout.plot.h}" stroke="${theme.gridColor}" stroke-width="1"/>`;
      }
      s += `<line x1="${cx}" y1="${layout.plot.y + layout.plot.h}" x2="${cx}" y2="${layout.plot.y + layout.plot.h + 4}" stroke="${theme.axisColor}" stroke-width="1"/>`;
      s += svgText(cx, tickY, formatNumber(v, fmt), {
        'text-anchor': 'middle', 'dominant-baseline': 'hanging',
        fill: theme.axisColor, 'font-size': theme.fontSize,
      });
    }
    if (ax.label) {
      const cx = layout.plot.x + layout.plot.w / 2;
      const cy = layout.plot.y + layout.plot.h + lineH + Math.round(lineH * 0.85);
      s += svgText(cx, cy, ax.label, {
        'text-anchor': 'middle', fill: theme.color,
        'font-size': theme.fontSize,
      });
    }
    return s;
  }

  // ---- PIE / DOUGHNUT --------------------------------------------------
  //
  // Single series; each value becomes a slice. Pie has solid slices, doughnut
  // has an annulus (inner radius = 0.6 * outer). Labels: percent + category
  // name. Slice labels go inside if the slice is large enough (>= 7%); below
  // that we draw them outside with a leader line, sweep-deconflicted by
  // angle so adjacent outside labels don't overlap.

  function renderPie(content, width, height, theme, isDoughnut) {
    const series = content.series && content.series[0];
    if (!series || !Array.isArray(series.values) || series.values.length === 0) {
      return placeholderSVG(width, height, 'No data', theme);
    }
    const cats = content.categories || series.values.map((_, i) => 'Slice ' + (i + 1));
    let total = 0;
    for (const v of series.values) {
      if (typeof v === 'number' && isFinite(v) && v > 0) total += v;
    }
    if (total <= 0) {
      return placeholderSVG(width, height, 'No positive values', theme);
    }

    // Layout: title + (legend) + plot. The plot is a square centered
    // horizontally; outer radius leaves room for outside labels.
    const layout = computePieLayout(content, width, height, theme);
    const cx = layout.plot.x + layout.plot.w / 2;
    const cy = layout.plot.y + layout.plot.h / 2;
    // Reserve ~25% of the smaller dimension for outside labels.
    const outsidePad = Math.max(theme.fontSize * 1.5, 24);
    const rOuter = Math.max(10, Math.min(layout.plot.w, layout.plot.h) / 2 - outsidePad);
    const rInner = isDoughnut ? rOuter * 0.6 : 0;

    let body = drawTitleSubtitle(content, layout, theme);

    // First pass: build slice info.
    const slices = [];
    let angle = -Math.PI / 2; // start at 12 o'clock
    for (let i = 0; i < series.values.length; i++) {
      const v = series.values[i];
      if (typeof v !== 'number' || !isFinite(v) || v <= 0) continue;
      const frac = v / total;
      const startA = angle;
      const endA = angle + frac * Math.PI * 2;
      angle = endA;
      const midA = (startA + endA) / 2;
      const palette = (content.style && content.style.palette) || theme.palette;
      const color = (series.colors && series.colors[i]) || palette[i % palette.length];
      slices.push({
        index: i, value: v, frac,
        startA, endA, midA,
        color,
        label: cats[i] || '',
        percent: (frac * 100),
      });
    }

    // Draw slices.
    for (const sl of slices) {
      const x1 = cx + Math.cos(sl.startA) * rOuter;
      const y1 = cy + Math.sin(sl.startA) * rOuter;
      const x2 = cx + Math.cos(sl.endA) * rOuter;
      const y2 = cy + Math.sin(sl.endA) * rOuter;
      const large = sl.frac > 0.5 ? 1 : 0;
      let d;
      if (isDoughnut) {
        const ix1 = cx + Math.cos(sl.endA) * rInner;
        const iy1 = cy + Math.sin(sl.endA) * rInner;
        const ix2 = cx + Math.cos(sl.startA) * rInner;
        const iy2 = cy + Math.sin(sl.startA) * rInner;
        d = `M ${x1.toFixed(2)} ${y1.toFixed(2)}`
          + ` A ${rOuter} ${rOuter} 0 ${large} 1 ${x2.toFixed(2)} ${y2.toFixed(2)}`
          + ` L ${ix1.toFixed(2)} ${iy1.toFixed(2)}`
          + ` A ${rInner} ${rInner} 0 ${large} 0 ${ix2.toFixed(2)} ${iy2.toFixed(2)}`
          + ` Z`;
      } else {
        d = `M ${cx.toFixed(2)} ${cy.toFixed(2)}`
          + ` L ${x1.toFixed(2)} ${y1.toFixed(2)}`
          + ` A ${rOuter} ${rOuter} 0 ${large} 1 ${x2.toFixed(2)} ${y2.toFixed(2)}`
          + ` Z`;
      }
      body += `<path d="${d}" fill="${svgEscape(sl.color)}" stroke="#ffffff" stroke-width="1"/>`;
    }

    // Labels: inside if frac >= 0.07, otherwise outside (with leader line).
    const insideR = isDoughnut ? (rOuter + rInner) / 2 : rOuter * 0.65;
    const labelPx = Math.round(theme.fontSize * 0.85);
    const insideLabels = [];
    const outsideSlices = [];
    for (const sl of slices) {
      if (sl.frac >= 0.07) {
        insideLabels.push(sl);
      } else {
        outsideSlices.push(sl);
      }
    }

    // Inside labels (centered on slice midpoint).
    for (const sl of insideLabels) {
      const lx = cx + Math.cos(sl.midA) * insideR;
      const ly = cy + Math.sin(sl.midA) * insideR;
      // Pick a contrasting label color: white on most palette colors works,
      // but flip to dark on very light fills.
      const fg = isLightHex(sl.color) ? '#222' : '#fff';
      body += svgText(lx, ly - labelPx * 0.55, sl.label, {
        'text-anchor': 'middle', 'dominant-baseline': 'middle',
        fill: fg, 'font-size': labelPx, 'font-weight': 600,
      });
      body += svgText(lx, ly + labelPx * 0.65, sl.percent.toFixed(0) + '%', {
        'text-anchor': 'middle', 'dominant-baseline': 'middle',
        fill: fg, 'font-size': labelPx,
      });
    }

    // Outside labels: deconflict Y positions sweep-style.
    // Group by left/right hemisphere, sort by Y, push apart if too close.
    const outsideR = rOuter + Math.max(8, theme.fontSize * 0.4);
    const minStep = labelPx * 1.6;
    const left = [], right = [];
    for (const sl of outsideSlices) {
      const lx = cx + Math.cos(sl.midA) * outsideR;
      const ly = cy + Math.sin(sl.midA) * outsideR;
      const txt = sl.label + ' (' + sl.percent.toFixed(0) + '%)';
      const entry = { sl, lx, ly, txt, side: lx < cx ? 'L' : 'R' };
      (entry.side === 'L' ? left : right).push(entry);
    }
    deconflictY(left, minStep);
    deconflictY(right, minStep);
    for (const e of [...left, ...right]) {
      // Leader line: slice edge → kink point at outsideR → label
      const sx = cx + Math.cos(e.sl.midA) * rOuter;
      const sy = cy + Math.sin(e.sl.midA) * rOuter;
      const kx = cx + Math.cos(e.sl.midA) * outsideR;
      const ky = e.ly;
      const tx = e.side === 'L' ? kx - 6 : kx + 6;
      body += `<polyline points="${sx.toFixed(1)},${sy.toFixed(1)} ${kx.toFixed(1)},${ky.toFixed(1)} ${tx.toFixed(1)},${ky.toFixed(1)}" fill="none" stroke="${theme.axisColor}" stroke-width="1"/>`;
      body += svgText(tx + (e.side === 'L' ? -4 : 4), ky, e.txt, {
        'text-anchor': e.side === 'L' ? 'end' : 'start',
        'dominant-baseline': 'middle',
        fill: theme.color, 'font-size': labelPx,
      });
    }

    body += drawLegend(content, layout, theme);
    return svgRoot(width, height, theme, body);
  }

  // computePieLayout — pie variants don't have axes, so the layout is just
  // title + legend + a square-ish plot area filling the rest.
  function computePieLayout(content, width, height, theme) {
    const padTop = 16, padRight = 16, padBottom = 16, padLeft = 16;
    const lineH = Math.round(theme.fontSize * 1.25);
    let titleH = 0;
    if (content.title) titleH += Math.round(theme.fontSize * 1.6) + 6;
    if (content.subtitle) titleH += Math.round(theme.fontSize * 1.1) + 4;
    const showLegend = legendShouldShow(content) || (Array.isArray(content.series) && content.series[0] && Array.isArray(content.series[0].values) && content.series[0].values.length > 0);
    // For pie, the legend is useful even with one series — show by default.
    const explicitOff = content.legend && content.legend.show === false;
    const finalShow = explicitOff ? false : showLegend;
    const legendPos = (content.legend && content.legend.position) || 'bottom';
    const legendBoxH = finalShow ? lineH + 6 : 0;

    const plotTop = padTop + titleH + (legendPos === 'top' ? legendBoxH : 0);
    const plotBottom = height - padBottom - (legendPos === 'bottom' ? legendBoxH : 0);

    return {
      title:  { x: padLeft, y: padTop, w: width - padLeft - padRight, h: titleH },
      legend: { x: padLeft,
                y: legendPos === 'bottom' ? plotBottom + 4 : padTop + titleH,
                w: width - padLeft - padRight,
                h: legendBoxH, position: legendPos, show: finalShow },
      plot:   { x: padLeft, y: plotTop, w: width - padLeft - padRight, h: plotBottom - plotTop },
    };
  }

  function isLightHex(hex) {
    if (!hex || typeof hex !== 'string') return false;
    let h = hex.trim();
    if (h[0] !== '#') return false;
    if (h.length === 4) h = '#' + h[1] + h[1] + h[2] + h[2] + h[3] + h[3];
    if (h.length !== 7) return false;
    const r = parseInt(h.slice(1, 3), 16);
    const g = parseInt(h.slice(3, 5), 16);
    const b = parseInt(h.slice(5, 7), 16);
    if (!isFinite(r) || !isFinite(g) || !isFinite(b)) return false;
    // Perceptual luminance approximation.
    const lum = 0.2126 * r + 0.7152 * g + 0.0722 * b;
    return lum > 180;
  }

  // deconflictY pushes entries apart vertically until each is at least
  // minStep pixels from the next. Mutates entries' .ly in place.
  function deconflictY(entries, minStep) {
    if (entries.length < 2) return;
    entries.sort((a, b) => a.ly - b.ly);
    for (let i = 1; i < entries.length; i++) {
      const need = entries[i - 1].ly + minStep;
      if (entries[i].ly < need) entries[i].ly = need;
    }
    // Walk back if we pushed past the bottom — pull the chain up.
    // (Not strictly required; pie legend lives below so we have room.)
  }

  // ---- Export ----------------------------------------------------------

  window.Slides = window.Slides || {};
  window.Slides.chart = {
    renderChart,
    renderChartsIn,
    renderChartNode,
  };
})();
