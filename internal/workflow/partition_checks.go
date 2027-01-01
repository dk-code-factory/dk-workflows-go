package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// The caller supplies the runner output. Parsing and tree checks do not
// authenticate the caller as a CI provider.
func partitionCheck(ctx context.Context, boundary value.Map, validation any) (value.Map, error) {
	result := value.Map{"branch": boundary["branch"], "head": boundary["head"], "tree": boundary["tree"], "target": boundary["target"], "tree_replay": "pass"}
	if value.Text(validation) {
		result["source"] = "caller_note"
		result["note"] = validation
		return result, nil
	}
	report := value.Obj(validation)
	if len(report) != 4 || report["head"] != boundary["head"] || report["tree"] != boundary["tree"] || !value.Text(report["command"]) || !value.Text(report["output"]) {
		return nil, errors.New("partition test report requires the tested head, tree, command and output")
	}
	output := []byte(value.String(report["output"]))
	tests, err := ci.NamedStepTests(ctx, output, "success")
	if err != nil || len(tests) == 0 {
		return nil, errors.Join(err, errors.New("partition requires a complete passing named test report"))
	}
	for _, test := range tests {
		if test.Outcome != "pass" {
			return nil, errors.New("partition tests did not all pass")
		}
	}
	result["source"], result["command"], result["tests"], result["output_sha256"] = "caller_report", report["command"], value.Clone(tests), value.Hash(output)
	return result, nil
}
