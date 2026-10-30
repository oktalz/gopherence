package model

import (
	"encoding/json"
	"reflect"
	"strings"
)

// Engine is a vendored third-party renderer (ui/static) whose input syntax
// deck authors write by hand. Its majors can break that syntax or change how
// it renders, so every element of its type records, in
// content.engineVersion, the engine's Compat version at the time its
// authored fields last changed. After a future bump, that tells which
// elements were written for which version — what to re-check, or what to
// route to a kept-around older bundle.
//
// An element without engineVersion predates the tracking (mermaid <= 11,
// KaTeX <= 0.16); it gets stamped the next time it is edited.
type Engine struct {
	// Name of the library, for messages.
	Name string
	// Version is the exact vendored version. ui's engines test asserts the
	// bundle under ui/static carries it, so bumping the file without this
	// (or the reverse) fails the build.
	Version string
	// Authored are the content keys whose change re-stamps the element:
	// what the engine interprets, not cosmetic wrapper fields such as size
	// or background (a canvas rescale must not restamp).
	Authored []string
}

// Compat is the part of Version an element records: the major, or
// major.minor while the major is 0 (pre-1.0 minors break, KaTeX's did).
func (e Engine) Compat() string {
	parts := strings.SplitN(e.Version, ".", 3)
	if parts[0] == "0" && len(parts) > 1 {
		return parts[0] + "." + parts[1]
	}
	return parts[0]
}

// Engines maps an element type to the engine that renders it.
var Engines = map[string]Engine{
	"mermaid": {Name: "mermaid", Version: "12.2.0", Authored: []string{"source", "theme", "look", "layout"}},
	"math":    {Name: "katex", Version: "0.19.1", Authored: []string{"latex", "displayMode"}},
}

// engineVersionKey is the content key holding the stamped Compat version.
const engineVersionKey = "engineVersion"

// EngineVersion returns the engine version an element was authored for
// ("" when it predates tracking or its type has no engine).
func EngineVersion(el Element) string {
	if _, ok := Engines[el.Type]; !ok || len(el.Content) == 0 {
		return ""
	}
	var c struct {
		V string `json:"engineVersion"`
	}
	_ = json.Unmarshal(el.Content, &c)
	return c.V
}

// StampEngineVersions sets content.engineVersion on every engine-rendered
// element of sl (container children included) against prev(), the slide as
// stored before this write (only loaded when sl has such elements):
//   - new element (id not in prev): keeps an engineVersion it already
//     carries (pasted/imported from elsewhere), else the current Compat;
//   - authored fields unchanged: keeps prev's stamp (or its absence), so
//     clients that drop the key, merges and bulk rewrites don't restamp;
//   - authored fields changed: the current Compat.
//
// Content of elements whose stamp changes is re-encoded (keys sorted);
// sl.Elements is copied first, never mutated in place.
func StampEngineVersions(sl *Slide, prev func() Slide) {
	if !hasEngineElements(sl.Elements) {
		return
	}
	old := map[string]Element{}
	indexElements(prev().Elements, old)
	if out, changed := stampElements(sl.Elements, old); changed {
		sl.Elements = out
	}
}

func hasEngineElements(els []Element) bool {
	for _, el := range els {
		if _, ok := Engines[el.Type]; ok {
			return true
		}
		if hasEngineElements(ContainerChildren(el)) {
			return true
		}
	}
	return false
}

func indexElements(els []Element, into map[string]Element) {
	for _, el := range els {
		into[el.ID] = el
		indexElements(ContainerChildren(el), into)
	}
}

func stampElements(els []Element, old map[string]Element) ([]Element, bool) {
	var out []Element
	for i, el := range els {
		next, changed := stampElement(el, old)
		if !changed {
			continue
		}
		if out == nil {
			out = make([]Element, len(els))
			copy(out, els)
		}
		out[i] = next
	}
	if out == nil {
		return els, false
	}
	return out, true
}

func stampElement(el Element, old map[string]Element) (Element, bool) {
	if el.Type == "container" {
		var c map[string]json.RawMessage
		if json.Unmarshal(el.Content, &c) != nil {
			return el, false
		}
		kids := ContainerChildren(el)
		next, changed := stampElements(kids, old)
		if !changed {
			return el, false
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return el, false
		}
		c["children"] = raw
		return withContent(el, c)
	}
	eng, ok := Engines[el.Type]
	if !ok {
		return el, false
	}
	var cur map[string]json.RawMessage
	if json.Unmarshal(el.Content, &cur) != nil || cur == nil {
		return el, false
	}
	have := rawString(cur[engineVersionKey])
	want := eng.Compat()
	if p, ok := old[el.ID]; ok && p.Type == el.Type {
		var prev map[string]json.RawMessage
		if json.Unmarshal(p.Content, &prev) == nil && sameAuthored(eng, cur, prev) {
			want = rawString(prev[engineVersionKey])
		}
	} else if have != "" {
		want = have
	}
	if want == have {
		return el, false
	}
	if want == "" {
		delete(cur, engineVersionKey)
	} else {
		cur[engineVersionKey], _ = json.Marshal(want)
	}
	return withContent(el, cur)
}

// sameAuthored compares the authored keys by decoded value, so re-encoding
// differences (escaping, whitespace) don't count as edits.
func sameAuthored(eng Engine, a, b map[string]json.RawMessage) bool {
	for _, k := range eng.Authored {
		var va, vb any
		if len(a[k]) > 0 {
			_ = json.Unmarshal(a[k], &va)
		}
		if len(b[k]) > 0 {
			_ = json.Unmarshal(b[k], &vb)
		}
		if !reflect.DeepEqual(va, vb) {
			return false
		}
	}
	return true
}

func rawString(raw json.RawMessage) string {
	var s string
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

func withContent(el Element, c map[string]json.RawMessage) (Element, bool) {
	raw, err := json.Marshal(c)
	if err != nil {
		return el, false
	}
	el.Content = raw
	return el, true
}
