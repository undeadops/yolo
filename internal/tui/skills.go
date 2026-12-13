package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/undeadops/yolo/internal/skills"
)

// skillMarker separates what the user typed from the skill text sent with it.
const skillMarker = "\n\n[yolo: the user started the skill "

// skillCommand runs /name as a skill when one has that name. It returns false
// when no skill matches, so the caller can show the help instead.
func (m *Model) skillCommand(name, arg string) (tea.Cmd, bool) {
	list := skills.ForUser(m.eng.Skills())
	s, ok := skills.Find(list, strings.TrimPrefix(name, "/"))
	if !ok {
		return nil, false
	}
	if m.modelRef == "" {
		m.notice("no model selected: type /model first")
		return nil, true
	}
	typed := strings.TrimSpace(name + " " + arg)
	prompt, err := skillPrompt(s, typed, arg)
	if err != nil {
		m.notice("skill " + s.Name + ": " + err.Error())
		return nil, true
	}
	m.blocks = append(m.blocks, block{kind: blockUser, text: typed})
	m.refresh()
	return m.startTurn(prompt, nil), true
}

// skillPrompt is what the model receives when the user starts a skill: their
// own words first, then the skill's instructions.
func skillPrompt(s skills.Skill, typed, arg string) (string, error) {
	text, err := s.Render()
	if err != nil {
		return "", err
	}
	prompt := typed + skillMarker + `"` + s.Name + `". Follow its instructions.]` + "\n\n" + text
	if arg != "" {
		prompt += "\n\nTask from the user: " + arg
	}
	return prompt, nil
}

// skillsList shows the skills available to the user.
func (m *Model) skillsList() {
	all := m.eng.Skills()
	if len(all) == 0 {
		m.notice("no skills found. Put a folder with a SKILL.md in .yolo/skills, .claude/skills or .agents/skills (in the project or your home), or add paths with the \"skills\" config.")
		return
	}
	var b strings.Builder
	b.WriteString("skills (type /name to start one):")
	for _, s := range all {
		tag := ""
		switch {
		case s.ModelHidden:
			tag = " [you only]"
		case s.UserHidden:
			tag = " [model only]"
		}
		desc := s.Description
		if len(desc) > 90 {
			desc = desc[:90] + "…"
		}
		fmt.Fprintf(&b, "\n  /%s%s  %s", s.Name, tag, desc)
	}
	m.notice(b.String())
}

// stripSkillExpansion returns what the user typed from a stored skill prompt.
func stripSkillExpansion(text string) string {
	if typed, _, ok := strings.Cut(text, skillMarker); ok {
		return typed
	}
	return text
}
