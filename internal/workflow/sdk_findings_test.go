package workflow

import (
	"errors"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dkropachev/universal-ai-sdk/data"
)

// A projection may point at retained evidence, but cannot replace its contents.
type findingDisposition struct {
	ID           string `json:"id"`
	Finding      string `json:"finding"`
	Revision     string `json:"revision"`
	Review       string `json:"review"`
	Verification string `json:"verification"`
	Status       string `json:"status"`
}

func TestSDKFindingProjection(t *testing.T) {
	t.Parallel()
	const revision = "source-v1"
	findings := []any{value.Map{"id": "a", "message": "missing bound"}, value.Map{"id": "b", "message": "stale count"}}
	review := Outcome{NativeEvidence: value.Map{"receipt": "review-1"}, Report: value.Map{"findings": findings}}
	verifier := Outcome{NativeEvidence: value.Map{"receipt": "verification-1"}, Report: value.Map{"dispositions": []any{
		value.Map{"id": "b", "status": "resolved", "reason": "count refreshed", "references": []any{"src:8"}},
		value.Map{"id": "a", "status": "confirmed", "reason": "unchecked offset", "references": []any{"src:3"}},
	}}}
	original := value.MustDigest([]Outcome{review, verifier})
	fields := []string{"id", "finding", "revision", "review", "verification", "status"}
	properties := map[string]any{}
	for _, key := range fields {
		properties[key] = map[string]any{"type": "string", "minLength": 1}
	}
	contract, err := data.JSONContract[findingDisposition]("finding/v1", map[string]any{
		"type": "object", "required": fields, "additionalProperties": false, "properties": properties,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	project := func(current string, rows []findingDisposition) ([]any, error) {
		if current != revision || len(review.NativeEvidence) == 0 || len(verifier.NativeEvidence) == 0 {
			return nil, errors.New("stale source or missing evidence")
		}
		if _, err := verifyFixReport(verifier.Report, findings); err != nil {
			return nil, err
		}
		var dispositions []any
		for _, row := range rows {
			raw, err := contract.Encode(row)
			if err != nil {
				return nil, err
			}
			decoded, err := contract.Decode(raw)
			if err != nil {
				return nil, err
			}
			var match value.Map
			for _, f := range value.List(review.Report["findings"]) {
				if value.Obj(f)["id"] == decoded.ID && value.MustDigest(f) == decoded.Finding {
					match = value.Obj(f)
				}
			}
			if match == nil || decoded.Revision != current || decoded.Review != value.MustDigest(review.NativeEvidence) || decoded.Verification != value.MustDigest(verifier.NativeEvidence) {
				return nil, errors.New("incorrect evidence binding")
			}
			var disposition value.Map
			for _, d := range value.List(verifier.Report["dispositions"]) {
				if value.Obj(d)["id"] == decoded.ID && value.Obj(d)["status"] == decoded.Status {
					disposition = value.Obj(d)
				}
			}
			if disposition == nil {
				return nil, errors.New("unsupported status")
			}
			dispositions = append(dispositions, disposition)
		}
		report := value.Clone(verifier.Report).(value.Map)
		report["dispositions"] = dispositions
		return verifyFixReport(report, findings)
	}
	a := findingDisposition{"a", value.MustDigest(findings[0]), revision, value.MustDigest(review.NativeEvidence), value.MustDigest(verifier.NativeEvidence), "confirmed"}
	b := a
	b.ID, b.Finding, b.Status = "b", value.MustDigest(findings[1]), "resolved"
	rows := []findingDisposition{a, b}
	confirmed, err := project(revision, rows)
	if err != nil || !value.Equal(confirmed, findings[:1]) {
		t.Fatal(confirmed, err)
	}
	if _, err = project("source-v2", rows); err == nil {
		t.Fatal("accepted stale source")
	}
	for _, invalid := range [][]findingDisposition{{a}, {a, a}} {
		if _, err = project(revision, invalid); err == nil {
			t.Fatal("accepted incomplete coverage")
		}
	}
	for _, change := range []func(*findingDisposition){
		func(r *findingDisposition) { r.Finding = b.Finding },
		func(r *findingDisposition) { r.Revision = "source-v0" },
		func(r *findingDisposition) { r.Status = "resolved" },
		func(r *findingDisposition) { r.Verification = r.Review },
		func(r *findingDisposition) { r.Review = "" },
	} {
		changed := a
		change(&changed)
		if _, err = project(revision, []findingDisposition{changed, b}); err == nil {
			t.Fatal("accepted altered projection", changed)
		}
	}
	if value.MustDigest([]Outcome{review, verifier}) != original {
		t.Fatal("native evidence changed")
	}
}
