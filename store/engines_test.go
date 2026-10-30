package store

import (
	"encoding/json"
	"testing"

	"github.com/oktalz/gopherence/model"
)

// WriteSlide stamps engine elements against what is on disk, so the stamp
// survives clients that send the element back without it.
func TestWriteSlideStampsEngineVersion(t *testing.T) {
	st := newTestStore(t)
	cur := model.Engines["mermaid"].Compat()
	write := func(content string) string {
		t.Helper()
		sl, err := st.WriteSlide(model.Slide{ID: "s1", Elements: []model.Element{{ID: "m", Type: "mermaid", Content: json.RawMessage(content)}}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := st.ReadSlide(sl.ID)
		if err != nil {
			t.Fatal(err)
		}
		return model.EngineVersion(got.Elements[0])
	}
	if v := write(`{"source":"graph TD; A-->B"}`); v != cur {
		t.Fatalf("new element: engineVersion %q, want %q", v, cur)
	}
	// Plant an older stamp on disk (WriteSlide itself would refuse to change
	// the stamp of unchanged content), then resave unchanged without the key.
	if err := writeJSONAtomicInRoot(st.slidesRoot, "s1.json", model.Slide{ID: "s1", Version: 1, Elements: []model.Element{{ID: "m", Type: "mermaid", Content: json.RawMessage(`{"source":"graph TD; A-->B","engineVersion":"11"}`)}}}); err != nil {
		t.Fatal(err)
	}
	st.slideCache.invalidate("s1")
	if v := write(`{"source":"graph TD; A-->B","background":"#fff"}`); v != "11" {
		t.Errorf("unchanged resave: engineVersion %q, want 11 kept", v)
	}
	if v := write(`{"source":"graph TD; A-->C"}`); v != cur {
		t.Errorf("edited source: engineVersion %q, want %q", v, cur)
	}
}
