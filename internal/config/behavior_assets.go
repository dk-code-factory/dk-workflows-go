package config

import (
	_ "embed"
	"errors"
	"path"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Use the compiled resolver's source identity even when the assignment
// runs outside a source checkout.
//
//go:embed behavior.go
var behaviorResolver []byte

func (b Behavior) AssetDigests() (value.Map, error) {
	roles, err := Roles(b.Skill)
	if err != nil {
		return nil, err
	}
	prompt := roles[b.Role]
	if prompt == "" {
		return nil, errors.New("unknown behavior role")
	}
	entry := path.Join(path.Dir(path.Dir(prompt)), "SKILL.md")
	raw, err := workflows.Assets.ReadFile(entry)
	if err != nil {
		return nil, err
	}
	out := value.Map{"behavior_contract": value.Hash(behaviorResolver), "behavior_entry": value.Hash(raw)}
	if !b.Overridden {
		raw, err := workflows.Assets.ReadFile(prompt)
		if err != nil {
			return nil, err
		}
		out["behavior_default"] = value.Hash(raw)
	}
	return out, nil
}
