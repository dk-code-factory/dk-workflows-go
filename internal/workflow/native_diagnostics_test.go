package workflow

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestUnsupportedReviewerDiagnostic(t *testing.T) {
	t.Parallel()
	e := Engine{Worker: &SDKWorker{Provider: "unsupported"}}
	err := e.preflightNativeReviewer(Request{Role: "reviewer"})
	d := value.Obj(diagnostics.Failure(err)["diagnostic"])
	if err == nil || d["code"] != "execution_capability_missing" || d["dispatched"] != false {
		t.Fatal(err, d)
	}
}
