// Configure Prism's autoloader to read from our local /static/prism/components/.
// This keeps the editor/viewer/print working offline; if a slide uses an
// uncommon language we didn't vendor, the autoloader will silently fail
// (graceful: code still renders, just unhighlighted).
(function () {
  if (window.Prism && Prism.plugins && Prism.plugins.autoloader) {
    Prism.plugins.autoloader.languages_path = '/static/prism/components/';
    // Always-load list — keeps deps satisfied for languages whose grammar
    // depends on others (e.g. typescript -> javascript -> clike -> markup).
    Prism.plugins.autoloader.use_minified = true;
  }
})();
