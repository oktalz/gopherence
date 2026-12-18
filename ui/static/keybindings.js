// Shared keybindings store + matcher for editor and viewer.
//
// Bindings live in localStorage under `slides.keybindings` and look like:
//   { next: ["ArrowRight", "Space", "PageDown"],
//     prev: ["ArrowLeft", "PageUp"],
//     run:  ["r"],
//     menu: ["m"],
//     offline: ["o"] }
//
// Each entry is a canonical key name produced by canonKey(event). The viewer
// uses match() to translate a keydown event into one of "next" | "prev" |
// "run" | "menu" | "offline" | null; the presenter only asks for "offline".
// Stored bindings that predate an action fall back to its default. Editing
// happens in the floating panel in the editor; the viewer just reads.
(function () {
  const STORAGE_KEY = 'slides.keybindings';

  // Defaults preserve the pre-customization viewer behavior (arrow keys,
  // space, PgUp/PgDn). "r" was unused before so the run binding is additive.
  const DEFAULTS = Object.freeze({
    next: ['ArrowRight', 'ArrowDown', 'Space', 'PageDown'],
    prev: ['ArrowLeft', 'ArrowUp', 'PageUp'],
    run:  ['r'],
    menu: ['m'],
    offline: ['o'],
  });

  const ACTIONS = Object.freeze(['next', 'prev', 'run', 'menu', 'offline']);

  // canonKey turns a KeyboardEvent into a stable, comparable string. Single
  // printable characters use event.key lowercased ("a", "r", " " → "Space").
  // Non-printable keys use event.code/key as-is ("ArrowRight", "PageDown").
  // Modifier prefixes are dropped on purpose: bindings are bare keys, not
  // shortcuts, so Ctrl+R should not trigger the "run" binding.
  function canonKey(e) {
    if (!e) return '';
    if (e.ctrlKey || e.metaKey || e.altKey) return '';
    const k = e.key;
    if (!k) return '';
    if (k === ' ' || k === 'Spacebar') return 'Space';
    // Single-character printable keys: lowercase so 'r' and 'R' match the
    // same binding regardless of Shift state.
    if (k.length === 1) return k.toLowerCase();
    return k;
  }

  // displayName turns a canonical key into something human-readable for the
  // editor UI. Mostly identity, with a few prettifications.
  function displayName(k) {
    if (!k) return '';
    if (k === 'Space') return 'Space';
    if (k === 'ArrowLeft')  return '←';
    if (k === 'ArrowRight') return '→';
    if (k === 'ArrowUp')    return '↑';
    if (k === 'ArrowDown')  return '↓';
    if (k === 'PageUp')     return 'PgUp';
    if (k === 'PageDown')   return 'PgDn';
    if (k.length === 1)     return k.toUpperCase();
    return k;
  }

  function load() {
    let raw = null;
    try { raw = localStorage.getItem(STORAGE_KEY); } catch {}
    if (!raw) return cloneDefaults();
    let parsed;
    try { parsed = JSON.parse(raw); } catch { return cloneDefaults(); }
    if (!parsed || typeof parsed !== 'object') return cloneDefaults();
    const out = {};
    for (const a of ACTIONS) {
      const list = Array.isArray(parsed[a]) ? parsed[a].filter(x => typeof x === 'string' && x) : null;
      out[a] = list ? Array.from(new Set(list)) : DEFAULTS[a].slice();
    }
    return out;
  }

  function save(b) {
    try { localStorage.setItem(STORAGE_KEY, JSON.stringify(b)); } catch {}
    // Notify same-tab listeners; the native `storage` event only fires in
    // *other* tabs, so the editor's own viewer-tab needs this fallback if
    // they happen to be the same tab (rare, but cheap).
    try {
      window.dispatchEvent(new CustomEvent('slides-keybindings-changed', { detail: b }));
    } catch {}
  }

  function cloneDefaults() {
    const out = {};
    for (const a of ACTIONS) out[a] = DEFAULTS[a].slice();
    return out;
  }

  // match returns the action triggered by an event, or null. Skips when the
  // event target is an editable field, so typing "r" in a code textarea
  // doesn't fire a Run.
  function match(e, bindings) {
    if (!e) return null;
    const t = e.target;
    if (t) {
      const tag = t.tagName;
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return null;
      if (t.isContentEditable) return null;
    }
    const k = canonKey(e);
    if (!k) return null;
    const b = bindings || load();
    for (const a of ACTIONS) {
      if ((b[a] || []).includes(k)) return a;
    }
    return null;
  }

  window.SlidesKeybindings = {
    ACTIONS,
    DEFAULTS,
    canonKey,
    displayName,
    load,
    save,
    match,
  };
})();
