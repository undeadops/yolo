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
	blockQuestion // a question the model asked and the user's answer
	blockConsult  // another model's answer: model, question, then answer
	blockDiff     // a unified diff of files the tools changed
)

type block struct {
	kind blockKind
	text string
}

type renderOpts struct {
	width     int
	showTools bool // list every tool call instead of "+ N tools"
	busy      bool // a turn is running; the last tool group is still growing
	md        *mdCache
}

func splitLines(s string) []string { return strings.Split(s, "\n") }
func joinLines(l []string) string  { return strings.Join(l, "\n") }

// render lays the blocks out for a viewport of the given width.
func render(blocks []block, o renderOpts) string {
	wrap := lipgloss.NewStyle().Width(max(o.width, 10))
	var parts []string
	for i := 0; i < len(blocks); i++ {
		b := blocks[i]
		switch b.kind {
		case blockUser:
			parts = append(parts, bar(collapseLong(b.text, longUserLines), o.width, colAccent))
		case blockAssistant:
			parts = append(parts, o.md.render(b.text, o.width))
		case blockTool:
			j := i
			for j+1 < len(blocks) && blocks[j+1].kind == blockTool {
				j++
			}
			parts = append(parts, toolGroup(blocks[i:j+1], o, j == len(blocks)-1, wrap))
			i = j
		case blockNotice:
			parts = append(parts, wrap.Render(warnStyle.Render("◈ "+b.text)))
		case blockError:
			parts = append(parts, bar("error: "+b.text, o.width, colError))
		case blockQuestion:
			parts = append(parts, bar(b.text, o.width, colWarn))
		case blockConsult:
			parts = append(parts, consultView(b.text, o))
		case blockDiff:
			parts = append(parts, diffView(b.text, o.width))
		}
	}
	return strings.Join(parts, "\n\n")
}

// toolGroup summarizes consecutive tool calls the way opencode does:
// "+ 3 tools", or "⋮ 3 tools" while the group is still running.
func toolGroup(group []block, o renderOpts, last bool, wrap lipgloss.Style) string {
	if o.showTools {
		lines := make([]string, len(group))
		for i, b := range group {
			lines[i] = "• " + b.text
		}
		return wrap.Render(dimStyle.Render(strings.Join(lines, "\n")))
	}
	icon := "+"
	if o.busy && last {
		icon = "⋮"
	}
	noun := "tools"
	if len(group) == 1 {
		noun = "tool"
	}
	return dimStyle.Render(fmt.Sprintf("%s %d %s", icon, len(group), noun))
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
			case fantasy.FilePart:
				blocks = append(blocks, block{kind: blockNotice, text: "image attached (" + p.MediaType + ")"})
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

// consultView shows another model's answer: who was asked, what, and the reply.
func consultView(text string, o renderOpts) string {
	model, rest, _ := strings.Cut(text, "\n")
	question, answer, _ := strings.Cut(rest, "\n")
	head := warnStyle.Render("◈ consulted "+model) + dimStyle.Render(": "+collapseLong(question, 3))
	return head + "\n\n" + o.md.render(answer, o.width)
}
