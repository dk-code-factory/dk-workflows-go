package config

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestAssessmentOptions(t *testing.T) {
	t.Parallel()
	owner := value.Map{"architecture": value.Map{"auto_pick": value.Map{"mode": "manual"}, "scoring": value.Map{"profile": "auto"}}}
	legacy := value.Map{"evaluation_prompt": "controller", "selection": value.Map{"prompt": "controller choice"}}
	current := value.Map{"evaluation_prompt": "provider", "selection": value.Map{"mode": "automatic"}}
	for _, provider := range []string{"dk-workflows:dk-pr-alternatives", "dk-workflows:dk-issue-implementation-alternatives"} {
		local, err := AssessmentOptions(provider, owner, legacy, current)
		if err != nil {
			t.Fatal(err)
		}
		settings, err := loader(t).Effective(CanonicalSkill(provider), "github.com/o/r", "", local)
		if err != nil {
			t.Fatal(err)
		}
		opts := settings.Options
		selection := value.Obj(AssessmentPolicy("selection", opts)["selection"])
		if opts["evaluation_prompt"] != "provider" || selection["mode"] != "automatic" || selection["prompt"] != "controller choice" {
			t.Fatal(opts)
		}
		for _, stage := range []string{"assessment", "inventory", "comparison"} {
			before := AssessmentPolicy(stage, opts)
			if len(before) != 3 || before["scoring"] == nil || before["selection"] != nil || !value.Equal(before, AssessmentPolicy(stage, value.Merge(opts, value.Map{"selection": value.Map{"mode": "manual"}}))) {
				t.Fatal(before)
			}
			value.Obj(before["scoring"])["profile"] = "custom"
			if value.Obj(opts["scoring"])["profile"] != "auto" {
				t.Fatal("policy aliases source")
			}
		}
	}
}
