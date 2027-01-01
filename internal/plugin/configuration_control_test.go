package plugin

import (
	"context"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestConfigurationList(t *testing.T) {
	t.Parallel()
	m := testManager(t, func(context.Context, string, Input) (value.Map, error) {
		return value.Map{"complete": true, "report": value.Map{"private": "secret"}}, nil
	})
	ctx := t.Context()
	dir := t.TempDir()
	var ids []string
	for _, in := range []Input{
		{Skill: "dk-workflows:dk-config", Directory: dir, Request: "Private first"},
		{Skill: "dk-workflows:dk-config", Directory: dir, Request: "Private second"},
		{Skill: "dk-workflows:dk-config", Directory: dir, Request: "Private structured", Inputs: value.Map{"action": "history"}},
		{Skill: "dk-workflows:dk-config", Directory: t.TempDir(), Request: "Private other"},
		{Skill: "dk-workflows:dk-preferences", Directory: dir, Request: "Other skill"},
	} {
		got, err := m.Start(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		id := value.String(got["id"])
		ids = append(ids, id)
		waitTerminal(t, m, id)
	}
	f := ConfigurationFilter{Limit: 1}
	for i := 1; i >= 0; i-- {
		page, err := m.ListConfiguration(ctx, dir, f)
		rows, ok := page["requests"].([]value.Map)
		if err != nil || !ok || len(rows) != 1 || rows[0]["id"] != ids[i] || len(rows[0]) != 5 || rows[0]["created"] == nil || rows[0]["updated"] == nil || rows[0]["state"] == nil || rows[0]["pr"] == nil {
			t.Fatal(page, err)
		}
		f.Before = value.String(page["next_before"])
	}
	if f.Before != "" {
		t.Fatal(f)
	}
	for _, f := range []ConfigurationFilter{{Limit: 101}, {Limit: 1, Before: ids[3]}, {Limit: 1, State: "bogus"}} {
		if _, err := m.ListConfiguration(ctx, dir, f); err == nil {
			t.Fatal(f)
		}
	}
}
