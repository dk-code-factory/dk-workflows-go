package config

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func TestTaskGuidanceUpstreamFingerprint(t *testing.T) {
	t.Parallel()
	got, err := instructionDigest(SourcePolicy{Mode: "custom", Include: []string{"rules: φ,1.md"}, Exclude: []string{}}, value.Map{"rules: φ,1.md": "abc"})
	if err != nil || got != "c756cf4c7fabf0be2fc81a3c64070e317aa1edd4e36262d0bdd60a9021b43f3c" {
		t.Fatal(got, err)
	}
}
