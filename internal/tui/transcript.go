package tui

import (
	"fmt"
	"strings"

	"charm.land/fantasy"
	"charm.land/lipgloss/v2"
)

type blockKind int

const (
	blockUser blockKind = iota
	blockAssistant
	blockTool
	blockNotice
	blockError
)

type block struct {
	kind blockKind
	text string
}

var (
	userStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	toolStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	noticeStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	errorStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
)

// render lays the blocks out for a viewport of the given width.
func render(blocks []block, width int) string {
	wrap := lipgloss.NewStyle().Width(max(width, 10))
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		switch b.kind {
		case blockUser:
			parts = append(parts, wrap.Render(userStyle.Render("> "+b.text)))
		case blockAssistant:
			parts = append(parts, wrap.Render(b.text))
		case blockTool:
			parts = append(parts, wrap.Render(toolStyle.Render("• "+b.text)))
		case blockNotice:
			parts = append(parts, wrap.Render(noticeStyle.Render(b.text)))
		case blockError:
			parts = append(parts, wrap.Render(errorStyle.Render("error: "+b.text)))
		}
	}
	return strings.Join(parts, "\n\n")
}

// appendAssistant adds streamed text to the open assistant block, or starts one.
func appendAssistant(blocks []block, delta string) []block {
	if n := len(blocks); n > 0 && blocks[n-1].kind == blockAssistant {
		blocks[n-1].text += delta
		return blocks
	}
	return append(blocks, block{kind: blockAssistant, text: delta})
}

// fromMessages rebuilds a transcript from saved history.
func fromMessages(msgs []fantasy.Message) []block {
	var blocks []block
	for _, m := range msgs {
		for _, part := range m.Content {
			switch p := part.(type) {
			case fantasy.TextPart:
				switch m.Role {
				case fantasy.MessageRoleUser:
					blocks = append(blocks, block{kind: blockUser, text: p.Text})
				case fantasy.MessageRoleAssistant:
					blocks = append(blocks, block{kind: blockAssistant, text: p.Text})
				}
			case fantasy.ToolCallPart:
				blocks = append(blocks, block{kind: blockTool, text: toolLine(p.ToolName, p.Input)})
			}
		}
	}
	return blocks
}

func toolLine(name, input string) string {
	input = strings.Join(strings.Fields(input), " ")
	if r := []rune(input); len(r) > 100 {
		input = string(r[:100]) + "…"
	}
	return fmt.Sprintf("%s %s", name, input)
}
