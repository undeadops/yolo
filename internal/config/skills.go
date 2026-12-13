package config

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// SkillsConfig is the `skills` setting: `false` turns skills off, `true` or
// left out uses the standard folders, and an object can add folders and turn
// individual skills off.
type SkillsConfig struct {
	Off      bool     `json:"-"`
	Paths    []string `json:"paths"`    // extra folders holding skill folders; ~/ and relative paths allowed
	Disabled []string `json:"disabled"` // skill names to ignore

	reset bool
	set   bool
}

func (s *SkillsConfig) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	*s = SkillsConfig{set: true}
	switch string(data) {
	case "true":
		s.reset = true
		return nil
	case "false":
		s.Off = true
		return nil
	case "null":
		s.set = false
		return nil
	}
	type plain SkillsConfig
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("skills must be true, false, or an object with paths and disabled: %w", err)
	}
	s.Paths, s.Disabled = p.Paths, p.Disabled
	return nil
}

// merge applies a later config file: false turns skills off, true resets,
// an object adds its paths and disabled names to what came before.
func (s *SkillsConfig) merge(next SkillsConfig) {
	if !next.set {
		return
	}
	switch {
	case next.Off:
		s.Off = true
		return
	case next.reset:
		*s = SkillsConfig{set: true}
		return
	}
	s.Paths = append(s.Paths, next.Paths...)
	s.Disabled = append(s.Disabled, next.Disabled...)
}
