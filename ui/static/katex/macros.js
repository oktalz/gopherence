// Shared KaTeX macro definitions for slides decks. Loaded after
// katex.min.js on every page that renders math (viewer, print, editor)
// and read by each katex.render() call site via window.KATEX_MACROS.
//
// Why this exists: publisher-style LaTeX (revtex, iopart, AMS-Physics)
// uses upright shorthand macros like \rme (Euler's e), \rmd (differential
// d), \rmW (watts) that aren't part of standard LaTeX or KaTeX. Without
// these expansions, copy-pasting a journal-style equation into a slide
// renders the macros as red "unknown control sequence" text.
//
// Add new entries here whenever a deck author hits an undefined-macro
// red mark — the expansion is just whatever the original package
// defines, which is usually \mathrm{...}.
window.KATEX_MACROS = {
  "\\rme":   "\\mathrm{e}",
  "\\rmd":   "\\mathrm{d}",
  "\\rmi":   "\\mathrm{i}",
  "\\rmmax": "\\mathrm{max}",
  "\\rmmin": "\\mathrm{min}",
  "\\rmW":   "\\mathrm{W}",
};
