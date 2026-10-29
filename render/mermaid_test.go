package render

import (
	"strings"
	"testing"

	"github.com/oktalz/gopherence/model"
)

func TestRenderMermaidOptions(t *testing.T) {
	deck := func(theme, look, layout string) model.Deck {
		return model.Deck{Theme: model.Theme{MermaidTheme: theme, MermaidLook: look, MermaidLayout: layout}}
	}
	tests := []struct {
		name    string
		deck    model.Deck
		content model.MermaidContent
		want    []string
		notWant []string
	}{
		{
			name:    "built-in defaults",
			deck:    deck("", "", ""),
			want:    []string{`data-mermaid-theme="default"`},
			notWant: []string{"data-mermaid-look", "data-mermaid-layout"},
		},
		{
			name: "deck defaults apply",
			deck: deck("dark", "neo", "elk"),
			want: []string{`data-mermaid-theme="dark"`, `data-mermaid-look="neo"`, `data-mermaid-layout="elk"`},
		},
		{
			name:    "element overrides deck",
			deck:    deck("dark", "neo", "elk"),
			content: model.MermaidContent{Theme: "forest", Look: "handDrawn", Layout: "dagre"},
			want:    []string{`data-mermaid-theme="forest"`, `data-mermaid-look="handDrawn"`, `data-mermaid-layout="dagre"`},
		},
		{
			name:    "values are escaped",
			deck:    deck("", "", ""),
			content: model.MermaidContent{Look: `"><script>`},
			want:    []string{`data-mermaid-look="&#34;&gt;&lt;script&gt;"`},
			notWant: []string{`"><script>`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b strings.Builder
			renderMermaid(&b, tt.deck, model.Element{}, tt.content)
			out := b.String()
			for _, w := range tt.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing %s in %s", w, out)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(out, w) {
					t.Errorf("unexpected %s in %s", w, out)
				}
			}
		})
	}
}
