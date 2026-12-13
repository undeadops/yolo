package engine

import (
	"context"
	"os"
	"strings"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/skills"
)

// Skills returns the skills that apply now. They are read on every turn, so a
// new skill takes effect without restarting.
func (e *Engine) Skills() []skills.Skill {
	if e.Config == nil || e.Config.Skills.Off {
		return nil
	}
	home, _ := os.UserHomeDir()
	return skills.Load(e.Workspace.Root, home, skills.Options{
		Paths:    e.Config.Skills.Paths,
		Disabled: e.Config.Skills.Disabled,
	})
}

type skillInput struct {
	Name string `json:"name" description:"Name of the skill to load, from the list of available skills."`
}

// skillTool lets the model load a skill's full instructions on demand.
func (e *Engine) skillTool(list []skills.Skill) fantasy.AgentTool {
	return fantasy.NewParallelAgentTool("skill",
		"Load the full instructions of one of the available skills (listed in the system prompt) when the task matches it.",
		func(_ context.Context, in skillInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			s, ok := skills.Find(list, strings.TrimSpace(in.Name))
			if !ok {
				names := make([]string, len(list))
				for i, s := range list {
					names[i] = s.Name
				}
				return fantasy.NewTextErrorResponse("no skill named " + in.Name + ". Available: " + strings.Join(names, ", ")), nil
			}
			text, err := s.Render()
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			return fantasy.NewTextResponse(text), nil
		})
}

// skillRoots are the folders of every skill, readable by read_file.
func skillRoots(list []skills.Skill) []string {
	roots := make([]string, len(list))
	for i, s := range list {
		roots[i] = s.Dir
	}
	return roots
}
