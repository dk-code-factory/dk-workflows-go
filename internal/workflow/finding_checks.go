package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Each service candidate gets a separate read-only assignment before the
// joint verifier considers disagreements and chooses a public disposition.
func (e *Engine) checkCandidates(ctx context.Context, child Request, review value.Map, ancestors []string) (value.Map, error) {
	checks := value.Map{}
	for _, raw := range value.List(review["candidates"]) {
		candidate := value.Obj(raw)
		id := value.String(candidate["id"])
		if id == "" || checks[id] != nil {
			return nil, errors.New("ambiguous review candidate")
		}
		one := child
		one.ID += "/candidate/" + id
		one.Invocation.Instructions = "Independently investigate this single candidate against the current revision and discussion. Return complete, evidence, checklist, empty findings and exactly one disposition with id, status (confirmed, rejected or uncertain), severity, reason, nonempty references and, if confirmed, exact path and positive line. Do not edit or publish."
		one.Checklist = tasks.CompletionChecklist()
		one = one.withControllerEvidence("review_context", value.Merge(review, value.Map{"candidates": []any{candidate}}))
		one.Validate = func(report value.Map) error { _, err := incomingDispositions(report, []any{candidate}); return err }
		out, err := e.execute(ctx, one, ancestors)
		if err != nil || !outcomeSatisfied(out) || value.Equal(out.NativeEvidence, candidate["native"]) {
			return nil, errors.Join(err, errors.New("independent candidate verification incomplete"))
		}
		if err = one.Validate(out.Report); err != nil {
			return nil, err
		}
		checks[id] = value.Map{"task": one.ID, "native": out.NativeEvidence, "candidate": candidate, "disposition": value.List(out.Report["dispositions"])[0]}
	}
	return checks, nil
}

func (e *Engine) confirmChecks(ctx context.Context, checks, report value.Map) error {
	if checks == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, raw := range value.List(report["dispositions"]) {
		row := value.Obj(raw)
		id := value.String(row["id"])
		check := value.Obj(checks[id])
		candidate := value.Obj(check["candidate"])
		ref := value.Obj(check["native"])
		if id == "" || candidate["id"] != id || seen[id] || ref["task_id"] == value.Obj(candidate["native"])["task_id"] {
			return errors.New("missing independent candidate evidence")
		}
		seen[id] = true
		data, err := tasks.ValidateNativeReceiptOutput(ctx, e.Config.Locations, value.String(check["task"]), ref)
		if err != nil {
			return err
		}
		original, err := DecodeReport(string(data))
		if err != nil {
			return err
		}
		if _, err = incomingDispositions(original, []any{candidate}); err != nil {
			return err
		}
		witness := value.Obj(value.List(original["dispositions"])[0])
		if !value.Equal(witness, check["disposition"]) || row["status"] != witness["status"] || row["status"] == "confirmed" && (row["path"] != witness["path"] || !value.Equal(row["line"], witness["line"])) {
			return errors.New("conflicting review dispositions require reassessment")
		}
	}
	if len(seen) != len(checks) {
		return errors.New("incomplete independent finding coverage")
	}
	return nil
}
