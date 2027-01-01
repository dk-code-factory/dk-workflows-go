package config

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func TestConfigurationDiagnostic(t *testing.T) {
	t.Parallel()
	err := ValidateOptions(DevelopSkill, value.Map{"invalid": true})
	if err == nil || value.Obj(diagnostics.Failure(err)["diagnostic"])["code"] != "configuration_invalid" {
		t.Fatal(err)
	}
}
