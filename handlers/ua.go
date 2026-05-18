package handlers

import "strings"

// UAInfo is the best-effort, stdlib-only extraction of identifying bits
// from a User-Agent string. Good enough for an admin glance — not a
// fingerprint, not a security signal.
type UAInfo struct {
	Device  string `json:"device"`  // mobile | tablet | desktop
	OS      string `json:"os"`      // ios | android | macos | windows | linux | chromeos | other
	Browser string `json:"browser"` // chrome | safari | firefox | edge | opera | other
	Raw     string `json:"raw,omitempty"`
}

// ParseUA does coarse-grained user-agent classification with simple substring
// checks. UA strings lie all the time (Chrome on iOS still says "Safari" in
// some fields, every browser claims Mozilla, etc.), so the classifier picks
// the *most specific* token first and falls through.
//
// The intent is to render a friendly "iPhone · Safari" badge in the admin
// connections list, not to gate behavior.
func ParseUA(ua string) UAInfo {
	info := UAInfo{Device: "desktop", OS: "other", Browser: "other", Raw: ua}
	if ua == "" {
		return info
	}
	l := strings.ToLower(ua)

	// Order matters: ipad reports both iphone-like and mac-like strings in
	// some configurations, so check tablet markers before phone markers, and
	// platform-specific markers before generic ones.
	switch {
	case strings.Contains(l, "ipad"):
		info.Device, info.OS = "tablet", "ios"
	case strings.Contains(l, "iphone") || strings.Contains(l, "ipod"):
		info.Device, info.OS = "mobile", "ios"
	case strings.Contains(l, "android"):
		// Android tablets typically omit "Mobile" from the UA string —
		// that's the convention Google documents.
		if strings.Contains(l, "mobile") {
			info.Device = "mobile"
		} else {
			info.Device = "tablet"
		}
		info.OS = "android"
	case strings.Contains(l, "cros"):
		info.OS = "chromeos"
	case strings.Contains(l, "mac os x") || strings.Contains(l, "macintosh"):
		info.OS = "macos"
	case strings.Contains(l, "windows"):
		info.OS = "windows"
	case strings.Contains(l, "linux"):
		info.OS = "linux"
	}

	// Browser detection. Edge and Opera embed "Chrome" in their UA so they
	// must be checked first; Safari embeds "Version" so it has to come
	// after the Chrome-family checks too.
	switch {
	case strings.Contains(l, "edg/") || strings.Contains(l, "edge/"):
		info.Browser = "edge"
	case strings.Contains(l, "opr/") || strings.Contains(l, "opera"):
		info.Browser = "opera"
	case strings.Contains(l, "firefox/"):
		info.Browser = "firefox"
	case strings.Contains(l, "chrome/") || strings.Contains(l, "chromium/"):
		info.Browser = "chrome"
	case strings.Contains(l, "safari/"):
		info.Browser = "safari"
	}

	return info
}
