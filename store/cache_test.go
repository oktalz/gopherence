package store

import (
	"encoding/json"
	"testing"
)

// a minimal stand-in for the handlers' TerminalRun — the store is agnostic of
// the payload shape, so the test defines its own.
type cacheRun struct {
	SlideID string `json:"slideId"`
	ElID    string `json:"elId"`
	Text    string `json:"text"`
}

func TestTerminalRunCache_RoundTrip(t *testing.T) {
	st := newTestStore(t)

	want := []cacheRun{
		{SlideID: "01HSLIDEA", ElID: "el-1", Text: "alpha"},
		{SlideID: "01HSLIDEA", ElID: "el-2", Text: "beta"},
		{SlideID: "01HSLIDEB", ElID: "el-1", Text: "gamma"},
	}
	for _, r := range want {
		if err := st.SaveTerminalRun(r.SlideID, r.ElID, r); err != nil {
			t.Fatalf("SaveTerminalRun(%s,%s): %v", r.SlideID, r.ElID, err)
		}
	}

	got := loadRuns(t, st)
	if len(got) != 3 {
		t.Fatalf("loaded %d runs, want 3", len(got))
	}
	if got["01HSLIDEA:el-2"].Text != "beta" || got["01HSLIDEB:el-1"].Text != "gamma" {
		t.Fatalf("unexpected payloads: %+v", got)
	}

	// Overwrite must replace, not duplicate.
	if err := st.SaveTerminalRun("01HSLIDEA", "el-1", cacheRun{SlideID: "01HSLIDEA", ElID: "el-1", Text: "alpha2"}); err != nil {
		t.Fatal(err)
	}
	got = loadRuns(t, st)
	if len(got) != 3 || got["01HSLIDEA:el-1"].Text != "alpha2" {
		t.Fatalf("overwrite failed: %+v", got)
	}

	// Deleting one slide removes only its runs, and only by the "~" delimiter so
	// it can't prefix-match a sibling slide's files.
	if err := st.DeleteTerminalRunsForSlide("01HSLIDEA"); err != nil {
		t.Fatal(err)
	}
	got = loadRuns(t, st)
	if len(got) != 1 {
		t.Fatalf("after delete: %d runs, want 1: %+v", len(got), got)
	}
	if _, ok := got["01HSLIDEB:el-1"]; !ok {
		t.Fatalf("delete removed the wrong slide's runs: %+v", got)
	}
}

func TestLoadTerminalRuns_MissingDirIsEmpty(t *testing.T) {
	st := newTestStore(t)
	blobs, err := st.LoadTerminalRuns()
	if err != nil {
		t.Fatalf("LoadTerminalRuns on fresh deck: %v", err)
	}
	if len(blobs) != 0 {
		t.Fatalf("expected no blobs, got %d", len(blobs))
	}
}

func TestSanitizeCacheSeg(t *testing.T) {
	cases := map[string]string{
		"01HSLIDE-A_b": "01HSLIDE-A_b",
		"a/b":          "a_b",
		"../etc":       "___etc",
		"a:b~c":        "a_b_c",
		"":             "_",
	}
	for in, want := range cases {
		if got := sanitizeCacheSeg(in); got != want {
			t.Errorf("sanitizeCacheSeg(%q) = %q, want %q", in, got, want)
		}
	}
}

func loadRuns(t *testing.T, st *Store) map[string]cacheRun {
	t.Helper()
	blobs, err := st.LoadTerminalRuns()
	if err != nil {
		t.Fatalf("LoadTerminalRuns: %v", err)
	}
	out := make(map[string]cacheRun, len(blobs))
	for _, b := range blobs {
		var r cacheRun
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatalf("unmarshal cached run: %v", err)
		}
		out[r.SlideID+":"+r.ElID] = r
	}
	return out
}
