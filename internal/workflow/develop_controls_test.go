package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestDevelopmentActualAlternativesConfigChangesInFlight(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"assessment-result", "before-effect", "after-application", "unrelated", "unchanged"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			f.implement, f.bound = true, true
			f.policy = implementationUnrelatedPolicy()
			f.implementationEffects = []fileEffect{allImplementationEffects()[0]}
			changed := false
			var acceptedProof value.Map
			mutate := func() error {
				if changed {
					return nil
				}
				changed = true
				path, err := (config.Loader{Locations: f.loc}).ScopePath("")
				if err != nil {
					return err
				}
				current, err := storage.Read(path)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				if current == nil {
					current = value.Map{}
				}
				skill, role := "dk-workflows:dk-issue-alternatives", "assessment"
				if point == "unrelated" {
					skill, role = "dk-workflows:dk-pr-description", "default"
				}
				defaults := value.Obj(current["skill_defaults"])
				if defaults == nil {
					defaults = value.Map{}
					current["skill_defaults"] = defaults
				}
				defaults[skill] = value.Map{"behavior": value.Map{role: value.Map{"append": "Preserve callback ordering under the selected design."}}}
				return storage.Write(path, current)
			}
			f.beforeDevelop = func(r *Runtime) {
				if point == "assessment-result" {
					sdk := r.Engine.Worker.(*ManagedWorker).Worker.(*SDKWorker)
					backend := sdk.Backend
					sdk.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
						response, err := backend.Run(ctx, native, nil)
						payload, parseErr := value.Object([]byte(native.Prompt[strings.IndexByte(native.Prompt, '{'):]))
						if parseErr != nil {
							return response, parseErr
						}
						if strings.HasSuffix(value.String(payload["assignment"]), "/assessment") {
							err = errors.Join(err, mutate())
						}
						return response, err
					})
				}
				f.implementationFault = func(at string) error {
					selected := at == "before-intent" && (point == "before-effect" || point == "unrelated" || point == "unchanged") || at == "after-application" && point == "after-application"
					if !selected {
						return nil
					}
					if acceptedProof == nil {
						proof, err := r.developmentProof(context.Background())
						if err != nil {
							return err
						}
						acceptedProof = value.Clone(proof).(value.Map)
					}
					if point == "unchanged" {
						return nil
					}
					return mutate()
				}
			}
			status, err := f.run(nil)
			if err != nil {
				t.Fatal(status, err)
			}
			valid := point == "unchanged" || point == "unrelated"
			if (issueAlternativesReport(status)["prerequisite"] == "draft") != valid {
				t.Fatal("in-flight effective controls freshness wrong", point, status, f.calls)
			}
			if point != "unchanged" && !changed {
				t.Fatal("real external mutation not reached")
			}
			if point == "assessment-result" {
				if f.calls[f.id+"/issue-alternatives/comparison-0"] != 0 || f.calls[f.id+"/implementation"] != 0 {
					t.Fatal("superseded assessment released work", f.calls)
				}
				return
			}
			retained, err := f.last.developmentProof(context.Background())
			if err != nil || !value.Equal(retained, acceptedProof) {
				t.Fatal("current check rewrote immutable design", retained, err)
			}
			rows, err := f.last.Effects.SourceEdits("")
			if err != nil {
				t.Fatal(err)
			}
			if point == "before-effect" {
				for _, row := range rows {
					if value.Obj(row["observation"])["disposition"] == "applied" {
						t.Fatal("superseded controls edited source", rows)
					}
				}
				if _, err = os.Stat(filepath.Join(f.last.Directory, "new/created.go")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("blocked effect created target", err)
				}
			}
			if point == "after-application" || valid {
				if len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
					t.Fatal("applied historical fact lost", rows)
				}
			}
		})
	}
}
