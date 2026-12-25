package main

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestExplicitCoverageReplacesAnnotations(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"runtime/example.py", "dk-workflows:example"} {
		old := value.Map{"source_sha256": "same", "status": "partial", "scope": "old", "goImplementation": []any{"old.go"}}
		fresh := func() value.Map { return value.Map{"source_sha256": "same", "status": "pending"} }
		if got := annotate(key, fresh(), old, nil, false); !value.Equal(got, old) {
			t.Errorf("%s lost embedded annotations without a coverage file: %v", key, got)
		}
		if got := annotate(key, fresh(), old, value.Map{}, false); !value.Equal(got, fresh()) {
			t.Errorf("%s retained removed entry: %v", key, got)
		}
		coverage := value.Map{key: value.Map{"status": "partial", "scope": "new"}}
		want := value.Map{"source_sha256": "same", "status": "partial", "scope": "new"}
		if got := annotate(key, fresh(), old, coverage, false); !value.Equal(got, want) {
			t.Errorf("%s retained removed fields: %v", key, got)
		}
	}
}

func TestCandidateReusesOnlyUnchangedAnnotations(t *testing.T) {
	t.Parallel()
	const key = "runtime/example.py"
	old := value.Map{"source_sha256": "old", "status": "partial", "scope": "reviewed"}
	coverage := value.Map{key: value.Map{"status": "partial", "scope": "unreviewed"}}
	same := value.Map{"source_sha256": "old", "status": "pending"}
	if got := annotate(key, same, old, coverage, true); !value.Equal(got, old) {
		t.Fatal("unchanged source lost its reviewed scope", got)
	}
	changed := value.Map{"source_sha256": "new", "status": "pending"}
	if got := annotate(key, changed, old, coverage, true); got["status"] != "pending" || got["scope"] != nil {
		t.Fatal("changed source inherited annotations", got)
	}
}
