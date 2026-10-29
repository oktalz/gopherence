package pdf

import (
	"errors"
	"os"
	"os/exec"
	"runtime"

	"github.com/oktalz/gopherence/environment"
)

// ErrChromeNotFound is returned by Find (and surfaced by Generate) when no
// usable Chrome/Chromium binary can be located. Callers map this to a
// "PDF export needs Chrome installed" message rather than a hard 500.
var ErrChromeNotFound = errors.New("pdf: no Chrome/Chromium binary found")

// Find locates a Chrome/Chromium executable. Resolution order:
//  1. $GOPHERENCE_CHROME / legacy $SLIDES_CHROME (explicit operator override — wins unconditionally if set,
//     even to an absolute path that isn't on PATH).
//  2. Well-known command names on PATH.
//  3. Platform-specific absolute install paths.
//
// Returns ErrChromeNotFound if nothing usable turns up.
func Find() (string, error) {
	if env := environment.Getenv("CHROME"); env != "" {
		if _, err := os.Stat(env); err == nil {
			return env, nil
		}
		if p, err := exec.LookPath(env); err == nil {
			return p, nil
		}
	}

	names := []string{
		"google-chrome", "google-chrome-stable", "chromium", "chromium-browser",
		"chrome", "chrome-headless-shell", "msedge", "microsoft-edge",
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p, nil
		}
	}

	for _, p := range platformCandidates() {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", ErrChromeNotFound
}

// platformCandidates returns absolute paths to try per OS. Kept here so Find
// stays readable; the lists are best-effort and intentionally short.
func platformCandidates() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
	case "windows":
		var out []string
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if base := os.Getenv(env); base != "" {
				out = append(out,
					base+`\Google\Chrome\Application\chrome.exe`,
					base+`\Chromium\Application\chrome.exe`,
					base+`\Microsoft\Edge\Application\msedge.exe`,
				)
			}
		}
		return out
	default: // linux and friends
		return []string{
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/snap/bin/chromium",
			"/usr/bin/microsoft-edge",
		}
	}
}
