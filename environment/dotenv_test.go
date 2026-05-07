package environment

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseEnvLine(t *testing.T) {
	cases := []struct {
		name string
		in   string
		key  string
		val  string
		ok   bool
	}{
		{"blank", "", "", "", false},
		{"whitespace_only", "   \t  ", "", "", false},
		{"comment", "# hello", "", "", false},
		{"comment_indented", "   # hello", "", "", false},
		{"missing_eq", "FOO bar", "", "", false},
		{"simple", "FOO=bar", "FOO", "bar", true},
		{"export_prefix", "export FOO=bar", "FOO", "bar", true},
		{"export_extra_spaces", "export    FOO=bar", "FOO", "bar", true},
		{"key_trim", "  FOO  =bar", "FOO", "bar", true},
		{"value_leading_space_trimmed", "FOO= bar", "FOO", "bar", true},
		{"value_trailing_space_trimmed", "FOO=bar   ", "FOO", "bar", true},
		{"value_trailing_tab_trimmed", "FOO=bar\t", "FOO", "bar", true},
		{"empty_value", "FOO=", "FOO", "", true},
		{"inline_comment", "FOO=bar # baz", "FOO", "bar", true},
		{"inline_comment_no_space_kept_in_value", "FOO=bar#baz", "FOO", "bar#baz", true},
		{"double_quoted", `FOO="hello world"`, "FOO", "hello world", true},
		{"double_quoted_with_hash", `FOO="x # not a comment"`, "FOO", "x # not a comment", true},
		{"double_quoted_escapes", `FOO="line1\nline2\t!"`, "FOO", "line1\nline2\t!", true},
		{"double_quoted_escaped_quote", `FOO="say \"hi\""`, "FOO", `say "hi"`, true},
		{"double_quoted_unknown_escape_kept", `FOO="\z"`, "FOO", `\z`, true},
		{"single_quoted_verbatim", `FOO='line1\nline2'`, "FOO", `line1\nline2`, true},
		{"single_quoted_with_hash", `FOO='# not a comment'`, "FOO", "# not a comment", true},
		{"value_with_equals", "FOO=a=b=c", "FOO", "a=b=c", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k, v, ok := parseEnvLine(c.in)
			if ok != c.ok {
				t.Fatalf("ok = %v, want %v", ok, c.ok)
			}
			if !c.ok {
				return
			}
			if k != c.key {
				t.Fatalf("key = %q, want %q", k, c.key)
			}
			if v != c.val {
				t.Fatalf("val = %q, want %q", v, c.val)
			}
		})
	}
}

func TestLoadOne_AppliesAndOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	body := `# top comment
FOO=bar
BAZ="hello world"
QUX='raw \n no escape'
INLINE=value # trailing comment
EXPORTED_VAR=already-here
export OVERRIDDEN=after
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("OVERRIDDEN", "before")
	t.Setenv("FOO", "old")

	if err := LoadOne(path); err != nil {
		t.Fatalf("LoadOne: %v", err)
	}

	want := map[string]string{
		"FOO":          "bar",
		"BAZ":          "hello world",
		"QUX":          `raw \n no escape`,
		"INLINE":       "value",
		"EXPORTED_VAR": "already-here",
		"OVERRIDDEN":   "after", // proves it overlays
	}
	for k, v := range want {
		if got := os.Getenv(k); got != v {
			t.Errorf("env %s = %q, want %q", k, got, v)
		}
	}
}

func TestLoadOne_MissingFileIsNotAnError(t *testing.T) {
	if err := LoadOne(filepath.Join(t.TempDir(), "does-not-exist")); err != nil {
		t.Fatalf("missing file should not error, got %v", err)
	}
}

func TestLoadOne_MalformedLinesSkipped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	body := "no equals here\n\nGOOD=ok\n# also fine\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadOne(path); err != nil {
		t.Fatalf("LoadOne: %v", err)
	}
	if got := os.Getenv("GOOD"); got != "ok" {
		t.Errorf("GOOD = %q, want %q", got, "ok")
	}
}
