package config

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// FormatterEntry configures one formatter, following opencode's `formatter`
// block. For a built-in, omitted fields keep the built-in's value; a new name
// needs both Command and Extensions to be able to run.
type FormatterEntry struct {
	Name        string
	Disabled    bool
	Command     []string          // argument array; $FILE is the file's absolute path. nil = not set
	Environment map[string]string // added to the parent environment
	Extensions  []string          // with the leading dot, matched case-sensitively. nil = not set
}

// FormatterConfig is the `formatter` setting: `true` (the built-ins), `false`
// (none), or an object of overrides and additions, kept in file order because
// order decides which formatter is tried first. Left out, formatters are on.
type FormatterConfig struct {
	Off     bool
	Entries []FormatterEntry

	reset bool // `true`: drop inherited entries
	set   bool // the key was present
}

type formatterFields struct {
	Disabled    bool              `json:"disabled"`
	Command     []string          `json:"command"`
	Environment map[string]string `json:"environment"`
	Extensions  []string          `json:"extensions"`
}

func (f *FormatterConfig) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	*f = FormatterConfig{set: true}
	switch string(data) {
	case "true":
		f.reset = true
		return nil
	case "false":
		f.Off = true
		return nil
	case "null":
		f.set = false
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return fmt.Errorf("formatter must be true, false, or an object")
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		name, _ := keyTok.(string)
		var raw formatterFields
		if err := dec.Decode(&raw); err != nil {
			return fmt.Errorf("formatter %q: %w", name, err)
		}
		f.Entries = append(f.Entries, FormatterEntry{
			Name: name, Disabled: raw.Disabled, Command: raw.Command,
			Environment: raw.Environment, Extensions: raw.Extensions,
		})
	}
	return nil
}

// merge applies a later config file over this one, as opencode does: `false`
// turns formatting off, `true` resets to the built-ins, an object overrides
// fields of same-named entries and adds new ones, and `{}` changes nothing.
func (f *FormatterConfig) merge(next FormatterConfig) {
	if !next.set {
		return
	}
	switch {
	case next.Off:
		f.Off = true
		return
	case next.reset:
		f.Off, f.Entries = false, nil
		return
	}
	for _, e := range next.Entries {
		i := -1
		for j, have := range f.Entries {
			if have.Name == e.Name {
				i = j
			}
		}
		if i < 0 {
			f.Entries = append(f.Entries, e)
			continue
		}
		have := &f.Entries[i]
		have.Disabled = e.Disabled
		if e.Command != nil {
			have.Command = e.Command
		}
		if e.Extensions != nil {
			have.Extensions = e.Extensions
		}
		for k, v := range e.Environment {
			if have.Environment == nil {
				have.Environment = map[string]string{}
			}
			have.Environment[k] = v
		}
	}
}
