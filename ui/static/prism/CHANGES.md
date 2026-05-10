# Local changes to vendored Prism assets

This file tracks deviations from the upstream Prism distribution shipped in
this directory. **No upstream `.css` or `.js` file is patched in place.**
Any local fixes go into a sibling `slides-overrides.css` (or a sibling
script) that is loaded *after* the upstream files. That way `prism.min.css`,
the per-theme stylesheets, and the autoloader can be re-fetched from
upstream without losing local fixes — diff-and-replace, no merge work.

Anything in this directory not listed below is byte-for-byte upstream.

## slides-overrides.css

A small stylesheet loaded after `prism.min.css` and the active theme on
every page that uses Prism (editor, viewer, presenter, print). It contains
vendor resets — declarations that need to apply across every theme,
including dynamically-loaded scoped themes.

### Reset translucent background on `.token.operator` (and friends)

Upstream `prism.min.css` defines:

```css
.language-css .token.string,
.style .token.string,
.token.entity,
.token.operator,
.token.url {
  color: #9a6e3a;
  background: hsla(0, 0%, 100%, .5);
}
```

Prism uses that translucent white background to keep operators legible on
the *light* default theme. Every dark theme (Atom Dark, Dracula, One Dark,
…) inherits this rule unless it explicitly resets the operator background —
and most of them don't. The result was a faint white box behind every `=`,
URL, and CSS string in dark code blocks across the deck.

`slides-overrides.css` resets `background` to `transparent` for the same
selectors, with `!important`. The `!important` is intentional: per-element
themes are loaded by `scoped-loader.js`, which rewrites every selector to
sit under `.code-theme-X`, raising specificity beyond what a plain
`.token.operator` rule can beat via the cascade. Since this is a
vendor-reset declaration with no semantic content of its own, the
specificity hammer is the right tool.

The foreground `color` from each theme is unaffected — only the
`background` box is removed.

## Adding new overrides

If you need to patch Prism behavior again:

1. Add the rule (or rules) to `slides-overrides.css`.
2. Document **what** and **why** here, including which themes the bug was
   visible in and what the upstream rule looked like before. Future-you,
   running a Prism upgrade, will need that context.
3. Use `!important` only when the rule must beat scoped per-element themes.
   Plain selectors are enough when the rule only needs to beat
   `prism.min.css` itself.
4. Do not modify any vendored file in place.
