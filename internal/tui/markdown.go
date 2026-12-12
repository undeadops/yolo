package tui

import (
	"strings"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/styles"
)

// mdCache renders markdown and remembers results, since the same blocks are
// re-rendered on every update while one block streams.
type mdCache struct {
	width    int
	renderer *glamour.TermRenderer
	done     map[string]string
}

const maxCached = 300

func (c *mdCache) render(text string, width int) string {
	if width != c.width || c.renderer == nil {
		c.width, c.done = width, map[string]string{}
		c.renderer = newRenderer(width)
	}
	if out, ok := c.done[text]; ok {
		return out
	}
	out := text
	if c.renderer != nil {
		if rendered, err := c.renderer.Render(text); err == nil {
			out = strings.Trim(rendered, "\n")
		}
	}
	if len(c.done) >= maxCached {
		c.done = map[string]string{}
	}
	c.done[text] = out
	return out
}

// newRenderer returns glamour's dark style with the page margins removed, so
// the text lines up with everything else in the transcript.
func newRenderer(width int) *glamour.TermRenderer {
	style := styles.DarkStyleConfig
	zero := uint(0)
	style.Document.Margin = &zero
	style.Document.BlockPrefix, style.Document.BlockSuffix = "", ""
	r, err := glamour.NewTermRenderer(glamour.WithStyles(style), glamour.WithWordWrap(max(width, 20)))
	if err != nil {
		return nil
	}
	return r
}
