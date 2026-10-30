package ui

import (
	"strings"
	"testing"

	"github.com/oktalz/gopherence/model"
)

// model.Engines records which version each vendored engine is; elements are
// stamped with it. Keep the two in sync: bumping a bundle under static/
// without model.Engines (or the reverse) would stamp the wrong version.
func TestEngineVersionsMatchVendoredBundles(t *testing.T) {
	bundles := map[string]string{
		"mermaid": "static/mermaid/mermaid.min.js",
		"math":    "static/katex/katex.min.js",
	}
	for typ, eng := range model.Engines {
		path, ok := bundles[typ]
		if !ok {
			t.Errorf("no bundle path known for engine %q (%s)", typ, eng.Name)
			continue
		}
		b, err := staticFS.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `version:"`+eng.Version+`"`) {
			t.Errorf("%s: model.Engines says %s %s, but the bundle doesn't carry that version", path, eng.Name, eng.Version)
		}
	}
}
