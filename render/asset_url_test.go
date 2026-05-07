package render

import "testing"

func TestAssetURL(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", ""},
		{"pics/logo.png", "/assets/pics/logo.png"},
		{"deep/nested/file.go", "/assets/deep/nested/file.go"},

		// External and absolute paths pass through unchanged so authors
		// retain the escape hatch.
		{"https://example.com/x.png", "https://example.com/x.png"},
		{"http://example.com/x.png", "http://example.com/x.png"},
		{"data:image/png;base64,iVBOR", "data:image/png;base64,iVBOR"},
		{"/already/absolute.png", "/already/absolute.png"},
		{"/assets/explicit.png", "/assets/explicit.png"},
	}
	for _, c := range cases {
		if got := assetURL(c.in); got != c.want {
			t.Errorf("assetURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
