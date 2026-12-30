package environment

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadFiles checks which env files are read and that later ones win. The
// former slides.env names must be ignored.
func TestLoadFiles(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("slides.env", "T_OLD=1\n")
	write(filepath.Join(home, ".slides", "slides.env"), "T_OLD=2\n")
	write("gopherence.env", "T_A=project\nT_B=project\nT_C=project\n")
	write(".env", "T_B=dotenv\nT_C=dotenv\n")
	write(filepath.Join(home, ".gopherence", "gopherence.env"), "T_C=global\n")
	for _, name := range []string{"T_OLD", "T_A", "T_B", "T_C"} {
		t.Setenv(name, "")
	}

	Load()
	for name, want := range map[string]string{"T_OLD": "", "T_A": "project", "T_B": "dotenv", "T_C": "global"} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}
