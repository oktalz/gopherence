# Chart element

Charts are a first-class element type, like text or image. They render as inline SVG, scale crisply with the FHD canvas, and print to PDF without any extra setup.

This guide covers what charts can do, how to author them in the editor, every option in the schema, and how to hand-edit chart JSON when you need to.

---

## Quick start

1. Open the editor, click **+ Element → Chart**.
2. A starter bar chart with three categories appears. Click it to select.
3. The right inspector now shows a **Chart** panel with type, title, data table, axes, legend, and style. Edits update the chart live.
4. Save the deck (Ctrl/Cmd-S) and switch to **/view** or **/print** — same chart, no extra wiring.

---

## Supported types

| Type        | Notes |
|-------------|-------|
| `bar`       | Vertical bars, multi-series side-by-side, zero baseline forced. Negative values render below the zero line. |
| `line`      | Straight segments with circular markers; one path per series. |
| `area`      | Line with the area below filled at ~30% opacity. Multi-series areas overlap (no stacking yet). |
| `pie`       | Single series; one slice per category. Slices ≥ 7% get inside labels with %; smaller slices use outside labels with leader lines. |
| `doughnut`  | Pie with hollow center (inner radius = 60% of outer). Same labeling rules. |
| `scatter`   | Linear X axis (numeric, not categorical). Each series carries its own `points: [{x, y}]` list. |

---

## Authoring in the editor

### Adding a chart

Toolbar → **+ Element → Chart**. You get a default bar chart sized 900×600 inside the canvas.

Drag, resize, rotate, and align it like any other element. The chart re-renders to fit whenever the box changes size.

### The Chart inspector

Selecting a chart shows these sections in the right panel:

**Type / Title**
- **Type** — bar, line, pie, doughnut, area, scatter.
- **Title** — drawn above the plot, large, bold.
- **Subtitle** — drawn below the title, smaller, faded.

**Data**

A small spreadsheet:

| Category   | Series A | Series B | … |
|------------|----------|----------|---|
| Q1         | 12000    | 8500     |   |
| Q2         | 15400    | 9200     |   |
| …          | …        | …        |   |

- The first column is the X-axis category for that row.
- Each remaining column is one series; type a number to set its value.
- Click a header cell to rename the series (this is what shows in the legend).
- **+ Row** / **− Row** add/remove categories.
- **+ Series** / **− Series** add/remove columns.
- **Paste CSV…** reads your clipboard. If the first row contains non-numeric cells (typical headers), it's treated as series names; otherwise everything is data. Tab-separated values also work.

**Axes**
- **X label** / **Y label** — text shown next to the axis (Y label is rotated 90°).
- **X grid** / **Y grid** — checkboxes for grid lines (off by default).
- **Y format** — how Y values get printed:
  - none — `1234.5`
  - `%` percent — value × 100, with `%` suffix.
  - `$` currency — `$1,234.50`.
  - `k` — `1.2k`, `1.2M` for big values.
  - `M` — `1.2M`, `1.2B` for very big values.
- **Y min / Y max** — leave blank for auto. Setting one anchors the axis.

**Legend**
- **Show legend** — checkbox. Off by default for single-series charts; on by default for multi-series.
- **Position** — `bottom` or `top`.

**Style**
- **Background** — plot-area fill. Empty = transparent (slide background shows through).
- **Text color** — overrides the deck theme text color.
- **Font size** — base size for tick labels and legend, e.g. `26px`. Title and subtitle scale relative to this.

---

## CSV paste rules

- Separator is auto-detected: tab if any tab is present, otherwise comma.
- Newlines split rows.
- Header detection: if any cell after the first in row 1 fails to parse as a number, the whole first row becomes series names. Otherwise every row is data and series get default names (`Series 1`, `Series 2`, …).
- The first column is always the category.
- Quoting (`"…"`) is not supported in v1 — strip quotes before pasting if your data has commas inside fields.

---

## On-disk format

Each slide is a JSON file. A chart element's `content` matches this shape:

```jsonc
{
  "id": "el-1",
  "type": "chart",
  "position": { "x": 200, "y": 220 },
  "size":     { "w": 1520, "h": 760 },
  "transform": { "scale": { "x": 1, "y": 1 }, "rotate": 0, "skew": { "x": 0, "y": 0 } },
  "align":    { "h": "left", "v": "top" },
  "z": 2,
  "content": {
    "type": "bar",
    "title":    "Quarterly Revenue",
    "subtitle": "FY26",

    "categories": ["Q1", "Q2", "Q3", "Q4"],

    "series": [
      { "name": "EMEA",     "values": [120, 150, 180, 210], "color": "#3366ff" },
      { "name": "Americas", "values": [200, 220, 260, 300] },
      { "name": "APAC",     "values": [80,  110, 140, 170] }
    ],

    "xAxis": { "label": "",            "grid": false },
    "yAxis": { "label": "Revenue ($k)", "format": "k", "grid": true,
               "min": 0, "max": 320 },

    "legend": { "show": true, "position": "bottom" },

    "style": {
      "palette":    ["#3366ff", "#ee7733", "#33b87a"],
      "background": "",
      "fontSize":   "26px",
      "fontFamily": "system-ui, sans-serif",
      "color":      "#222"
    }
  }
}
```

### Field reference

#### `content.type` (required)
String. One of `"bar"`, `"line"`, `"pie"`, `"doughnut"`, `"area"`, `"scatter"`. Anything else is rejected by the validator.

#### `content.title`, `content.subtitle`
Optional strings. Drawn above the plot area. Title is bold and ~1.5× base font size; subtitle is ~1.05× and faded.

#### `content.categories`
Optional `[]string`. The X-axis labels for categorical charts (bar, line, area). Length must match each series's `values` length, or the slide write will be rejected. Ignored for `scatter`.

#### `content.series` (required, non-empty)
`[]ChartSeries`. Each series is one bar group / line / pie ring.

```jsonc
{
  "name":   "Optional series name (for legend)",
  "values": [12, 15, 18, 21],   // bar / line / area / pie / doughnut
  "points": [{ "x": 0, "y": 1 }], // scatter only
  "color":  "#3366ff",          // optional; falls back to palette
  "smooth": false               // line / area: cubic vs straight (deferred)
}
```

Rules enforced at write time:
- Categorical types use `values`, never `points`.
- Scatter uses `points`, never `values`.
- For `pie` and `doughnut`: exactly one series, all values ≥ 0.
- If `categories` is set, every series's `values` length must equal `categories.length`.

#### `content.xAxis` / `content.yAxis`
```jsonc
{
  "label":  "Revenue",   // optional; rotated for Y
  "min":    0,           // optional; null/missing = auto
  "max":    320,         // optional; null/missing = auto
  "format": "k",         // optional: "" | "%" | "$" | "k" | "M"
  "grid":   true         // optional; default false
}
```

The validator rejects `min >= max` when both are set.

#### `content.legend`
```jsonc
{
  "show":     true,        // default: true if multi-series, false otherwise
  "position": "bottom"     // "bottom" | "top"
}
```

Left/right positions are accepted by the schema but lay out the same as bottom in v1.

#### `content.style`
```jsonc
{
  "palette":    ["#3366ff", "#ee7733", "#33b87a"], // overrides default 8-color
  "background": "",       // plot SVG background; "" = transparent
  "fontSize":   "26px",   // base size; titles scale up from this
  "fontFamily": "system-ui, sans-serif",
  "color":      "#222"    // axis & label text color
}
```

All optional. Empty / missing fields fall back to:
- Palette: built-in 8-color sequence (`#3366ff`, `#ee7733`, `#33b87a`, `#cc3366`, `#9933cc`, `#aabb33`, `#33aacc`, `#ee44aa`).
- Font family: deck `theme.fontFamily`, then system sans-serif.
- Color: deck `theme.color`, then `#222`.

---

## Chart type cheatsheet

### Bar — categorical, multi-series

```jsonc
{
  "type": "bar",
  "categories": ["Mon", "Tue", "Wed", "Thu", "Fri"],
  "series": [
    { "name": "Sign-ups",  "values": [12, 15, 9, 18, 22] },
    { "name": "Conversions","values": [3,  4,  2, 5,  6] }
  ],
  "yAxis": { "grid": true }
}
```

- Bars are grouped per category, side-by-side per series.
- Bars use ~80% of each category slot; a 2-pixel gap between series within a slot.
- A zero baseline is always included; negative values draw downward.
- For multi-series the legend shows by default.

### Line — categorical, multi-series

```jsonc
{
  "type": "line",
  "categories": ["Jan", "Feb", "Mar", "Apr"],
  "series": [
    { "name": "London", "values": [4, 5, 8, 11] },
    { "name": "Tokyo",  "values": [6, 7, 10, 14] }
  ]
}
```

- Each series is a 2.5px-wide path with circular markers at every point.
- Missing values (NaN, null) are skipped; the path splits across the gap.
- Y axis range comes from the data, not from zero — better for tracking trends.

### Area — categorical, multi-series with filled regions

```jsonc
{
  "type": "area",
  "categories": ["Jan", "Feb", "Mar", "Apr", "May", "Jun"],
  "series": [
    { "name": "Free", "values": [12000, 15000, 17500, 19000, 22000, 26000] },
    { "name": "Pro",  "values": [3000,  3500,  4200,  5100,  6000,  7200] }
  ],
  "yAxis": { "format": "k", "grid": true }
}
```

- Each series is drawn as a filled region (color at 30% opacity) with the line on top in full color.
- The fill is closed back to the zero baseline. If `yAxis.min`/`max` excludes zero, the fill closes back to the bottom of the visible plot instead.
- Multi-series areas **overlap** in v1 — no stacking. Order series so the largest series is drawn last (back) for now.

### Pie — single series, one slice per category

```jsonc
{
  "type": "pie",
  "categories": ["Acme", "Globex", "Initech", "Umbrella", "Other"],
  "series": [
    { "values": [42, 28, 15, 10, 5] }
  ]
}
```

- Exactly one series. Negative values are rejected by the validator.
- Slices start at 12 o'clock and go clockwise.
- Each slice gets a 1px white separator stroke.
- **Labels:** slices ≥ 7% of total get inside labels (category name + percent) in white or dark text depending on slice color. Smaller slices show outside labels with a leader line, sweep-deconflicted by angle.

### Doughnut — pie with a hole

```jsonc
{
  "type": "doughnut",
  "categories": ["Compile", "Test", "Lint", "Package", "Deploy"],
  "series": [{ "values": [180, 240, 30, 60, 90] }]
}
```

- Same rules as pie. Inner radius is 60% of outer; doesn't currently expose a knob (will be in `style` later).

### Scatter — numeric X / Y points

```jsonc
{
  "type": "scatter",
  "series": [
    { "name": "Group A", "points": [
      { "x": 165, "y": 55 }, { "x": 170, "y": 60 }, { "x": 175, "y": 67 }
    ]},
    { "name": "Group B", "points": [
      { "x": 158, "y": 50 }, { "x": 167, "y": 58 }
    ]}
  ],
  "xAxis": { "label": "Height (cm)", "grid": true },
  "yAxis": { "label": "Weight (kg)", "grid": true }
}
```

- **No categories.** Each series carries its own `points: [{x, y}, …]` list.
- X axis is linear and uses `niceTicks`. Author overrides via `xAxis.min/max/format/grid` work.
- Each point is a circle sized from the base font size (~`0.18 × fontSize`).
- The inspector switches data-table mode automatically: when you pick `Scatter` from the type dropdown, the categorical spreadsheet is replaced with one (X, Y) table per series, and a **+ Point** button per series. Switching back to a categorical type converts existing scatter points back to a values list.

---

## Sizing and positioning

- The chart fills its element box (the position/size you set on the element). It doesn't reserve any extra space outside that box.
- Title, axes, and legend get carved out of the box; the remaining area is the plot.
- For readable charts, give bars/lines at least ~600×400 of canvas pixels. The default toolbar size is 900×600.
- Rotation, scale, and skew on the element work normally — the SVG inherits the CSS transform.

---

## Print and PDF export

- Charts render in the browser via `ui/chart.js`. Print (`/print` → `window.print()`) goes through the same DOM, so what you see is what you print — vector-crisp at any zoom.
- Animations are explicitly suppressed under `@media print`. (Today there are no chart animations anyway, but the rule is in place.)
- Slide thumbnails in the editor rail show a generic chart placeholder until full server-side thumbnailing lands. The actual viewer/editor canvas always shows the real chart.

---

## Theme integration

The deck theme (`deck.theme`) supplies font and color defaults that charts pick up automatically:

| Theme field          | Used as                              |
|----------------------|---------------------------------------|
| `theme.fontFamily`   | Chart text font, unless `style.fontFamily` overrides. |
| `theme.color`        | Axis/legend text color, unless `style.color` overrides. |
| `theme.chartPalette` | Series color palette, unless `style.palette` overrides. (Field is reserved — falls back to the built-in palette in v1.) |

To pin a chart's look regardless of theme, set the equivalent `content.style.*` field.

---

## Limits

- **Data is inline.** No external CSV/JSON references — slides are self-contained by design. If you want to ingest a CSV at author time, paste it into the data table; the values get baked into the slide.
- **No interactive tooltips in the viewer.** Presentations are watched, not explored. Hover tooltips in the editor inspector preview will land in a later pass.
- **CSV paste doesn't handle quoted commas.** Strip them or convert to TSV before pasting.
- **No syntax-highlighted JSON editor.** For now, the inspector is the authoring path; the JSON view is "open the slide file in a text editor".

---

## Hand-editing JSON

If you want to edit the chart in your editor of choice rather than the inspector:

1. Save the deck (so the slide is on disk).
2. Open `your-deck/slides/<slide-id>.json`.
3. Find your chart element by `id` or by `"type": "chart"`.
4. Edit `content`, save, refresh the editor. The store re-reads the file and validates it; an invalid chart returns a clear error and the previous version stays loaded.

The validator messages always include the element ID and a specific reason (e.g. `chart el-3: bar series 1 has 4 values but 5 categories`).

---

## Examples

The repo's `examples/` deck has six starter chart slides — one per supported type:

- [examples/slides/01HCHART-BAR.json](examples/slides/01HCHART-BAR.json) — multi-series bar with `k` Y-axis format.
- [examples/slides/01HCHART-LINE.json](examples/slides/01HCHART-LINE.json) — two-city temperature line chart, including negative values.
- [examples/slides/01HCHART-AREA.json](examples/slides/01HCHART-AREA.json) — Free vs Pro user growth, area fill.
- [examples/slides/01HCHART-PIE.json](examples/slides/01HCHART-PIE.json) — market share, one tiny slice using the leader-line label.
- [examples/slides/01HCHART-DOUGHNUT.json](examples/slides/01HCHART-DOUGHNUT.json) — build pipeline runtime breakdown.
- [examples/slides/01HCHART-SCATTER.json](examples/slides/01HCHART-SCATTER.json) — height vs weight, two clusters.

Run `go run . --dir examples` (or whatever your usual launch is) and open the editor to inspect them.

---

## See also

- [PLAN-charts.md](PLAN-charts.md) — phased roadmap, decisions, and what's coming.
- [CLAUDE.md](CLAUDE.md) — project invariants (FHD canvas, per-slide independence, print-first).
