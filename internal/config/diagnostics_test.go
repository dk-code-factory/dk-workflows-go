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

func TestAdmissionDiagnostic(t *testing.T) {
	t.Parallel()
	for _, fn := range []func() error{
		func() error { _, err := (Loader{}).Admit(t.Context(), Admission{}); return err },
		func() error { _, err := (Loader{}).AdmitProposal(t.Context(), Admission{}, nil); return err },
	} {
		err := fn()
		if err == nil || value.Obj(diagnostics.Failure(err)["diagnostic"])["code"] != "admission_required" {
			t.Fatal(err)
		}
	}
}
