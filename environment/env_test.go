package environment

import "testing"

func TestLookup_PrefersNewPrefixOverLegacy(t *testing.T) {
	t.Setenv("SLIDES_LOOKUP_PROBE", "legacy")
	if v, ok := Lookup("LOOKUP_PROBE"); !ok || v != "legacy" {
		t.Fatalf("legacy fallback: got %q, %v", v, ok)
	}
	t.Setenv("GOPHERENCE_LOOKUP_PROBE", "new")
	if v := Getenv("LOOKUP_PROBE"); v != "new" {
		t.Fatalf("new prefix should win: got %q", v)
	}
	if _, ok := Lookup("LOOKUP_PROBE_UNSET"); ok {
		t.Fatal("unset name reported as present")
	}
}
