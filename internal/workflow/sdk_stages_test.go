package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
	"github.com/dkropachev/universal-ai-sdk/collab"
)

type stageBackend func(context.Context, agents.Request) (agents.Response, error)

func (b stageBackend) Run(ctx context.Context, r agents.Request, _ func(agents.Event)) (agents.Response, error) {
	return b(ctx, r)
}

type pilotStage struct{ id, parent, reply string }

// Each participant has one read-only assignment. The backend cannot invoke
// native providers, repository tools or publication paths.
func runStagePilot(t *testing.T, root string, stages []pilotStage, held, release, forceStale string, inspect func(agents.Request)) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	text := agents.PipelineValueContract{Kind: agents.PipelineText, MaxBytes: 4096}
	graph := agents.PipelineGraph{Input: text}
	replies := map[string]string{}
	for _, s := range stages {
		replies[s.id] = s.reply
		stage := agents.PipelineStage{ID: s.id, Participant: s.id, Responsibility: s.id, Output: text, Input: agents.PipelineInputTransform{Mode: agents.PipelineIdentity, IncludeRoot: true, Output: text}, Branch: agents.PipelineBranchPolicy{Mode: agents.PipelineBranchTerminal}}
		if s.parent != "" {
			edge := s.parent + "-" + s.id
			graph.Edges = append(graph.Edges, agents.PipelineEdge{ID: edge, From: s.parent, To: s.id, Kind: agents.PipelineText, Condition: agents.PipelineEdgeSuccess})
			stage.Dependencies = []string{edge}
			stage.Input.IncludeRoot = false
			stage.Input.Sources = []agents.PipelineTransformSource{{EdgeID: edge, Kind: agents.PipelineText}}
			stage.Join = &agents.PipelineJoinPolicy{Mode: agents.PipelineAllSuccessful, Unselected: agents.PipelineUnselectedExclude, Failure: agents.PipelineFailureWait, PartialData: agents.PipelinePartialDataOmit, Empty: agents.PipelineEmptyReject, Unsatisfied: agents.PipelineCancelWork}
		}
		for _, child := range stages {
			if child.parent == s.id {
				stage.Branch.Mode = agents.PipelineBranchAll
			}
		}
		graph.Stages = append(graph.Stages, stage)
	}
	compiled, err := agents.CompilePipelineGraph(graph)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	outputs := map[string]string{}
	calls := map[string]int{}
	injected := false
	recovered := false
	policy := func(_ context.Context, r agents.PipelineWorkReport, s agents.PipelineWorkSnapshot) (agents.PipelineStatusDecision, error) {
		d := agents.PipelineStatusDecision{Revision: s.Revision}
		if a := r.Stage; a != nil {
			mu.Lock()
			if !injected && a.StageID == forceStale {
				injected = true
				d.Revision++
			}
			outputs[a.StageID] = a.Value.Text
			mu.Unlock()
			d.Stage = &agents.PipelineStageDecision{StageID: a.StageID, AssignmentID: a.AssignmentID, OutputID: a.OutputID, Epoch: a.Epoch, Accept: true, State: agents.PipelineSucceeded}
		} else if r.Host {
			d.Status = agents.WorkCompleted
		}
		return d, nil
	}
	work := make(chan agents.PipelineWork, 1)
	p, err := collab.NewPipeline(ctx, collab.PipelineOptions{Graph: compiled, StatusPolicy: policy, Work: work, Collaboration: agents.CollaborationOptions{Coordinator: &agents.CoordinatorOptions{Decisions: make(chan agents.CoordinatorDecision)}, EventCapacity: 256}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	configs := map[string]agents.AgentConfig{}
	for id := range replies {
		tools, err := p.Tools(id)
		if err != nil {
			t.Fatal(err)
		}
		configs[id] = agents.AgentConfig{Provider: agents.Codex, Tools: tools}
	}
	// Hold one root in flight through a sibling's commit. Concurrent
	// completions can invalidate a pending SDK status revision.
	started, committed := make(chan struct{}), make(chan struct{})
	backend := stageBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
		mu.Lock()
		calls[r.Participant]++
		mu.Unlock()
		inspect(r)
		wait := started
		if r.Participant == held {
			close(started)
			wait = committed
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return agents.Response{}, ctx.Err()
		}
		return agents.Response{Text: replies[r.Participant]}, nil
	})
	team, err := agents.New(agents.Options{Backend: backend, Agents: configs, Concurrency: len(stages), ProviderConcurrency: map[agents.Provider]int{agents.Codex: len(stages)}})
	if err != nil {
		t.Fatal(err)
	}
	defer team.Close()
	defer cancel()
	for id := range replies {
		a, err := team.Start(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err = p.Attach(id, a); err != nil {
			t.Fatal(err)
		}
	}

	work <- agents.PipelineWork{ID: "offline", Goal: "Read only", Input: agents.PipelineValue{Kind: agents.PipelineText, Text: root}}
	select {
	case a := <-p.Admissions():
		if !a.Admitted {
			t.Fatal(a)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	results := p.WorkStatusResults()
waiting:
	for {
		select {
		case r, ok := <-results:
			if !ok {
				results = nil
				continue
			}
			if errors.Is(r.Err, agents.ErrWorkStatusStale) && r.State == "rejected" && r.Stage != nil {
				// A sibling can change the SDK room revision while the policy runs.
				// Reassess the exact saved output under the SDK's stage attempt limit.
				snapshots := p.PipelineSnapshot()
				if len(snapshots) != 1 || snapshots[0].WorkID != r.WorkID || r.Stage.OutputID == "" {
					t.Fatal("missing rejected work", r)
				}
				snapshot := snapshots[0]
				matched := false
				for _, report := range snapshot.StageReports {
					if report.ID == r.ReportID && report.Stage != nil && report.Stage.OutputID == r.Stage.OutputID && report.Stage.StageID == r.Stage.StageID && report.Stage.AssignmentID == r.Stage.AssignmentID && report.Stage.Epoch == r.Stage.Epoch {
						matched = true
						break
					}
				}
				if !matched {
					t.Fatal("missing rejected output", r)
				}
				_, err := p.Core().ProposePipelineStage(agents.PipelineStageProposal{WorkID: r.WorkID, OutputID: r.Stage.OutputID, Revision: snapshot.Revision, Key: "reassess-" + r.ReportID})
				if err != nil {
					t.Fatal(err)
				}
				if r.Stage.StageID == forceStale {
					recovered = true
				}
				continue
			}
			if r.Err != nil {
				t.Fatal(r.Err)
			}
			if r.Stage != nil && r.Stage.StageID == release && r.State == "committed" {
				close(committed)
			}
		case o := <-p.Outcomes():
			if !o.Work.Settled || o.Work.Status != agents.WorkCompleted {
				t.Fatal(o.Work.Status)
			}
			break waiting
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if forceStale != "" && (!injected || !recovered) {
		t.Fatal("did not exercise stale status recovery")
	}
	for _, stage := range stages {
		if calls[stage.id] != 1 || outputs[stage.id] != stage.reply {
			t.Fatal(stage.id, calls, outputs)
		}
	}
	if len(outputs) != len(stages) {
		t.Fatal(outputs)
	}
	return outputs
}

func TestSDKReviewStages(t *testing.T) {
	t.Parallel()

	stages := []pilotStage{{"review", "", "finding-17"}, {"slow", "", "other-42"}, {"verify", "review", "verified-17"}, {"draft", "verify", "draft-17"}}
	runStagePilot(t, "source-7", stages, "slow", "draft", "", func(r agents.Request) {
		want := map[string]string{"review": "source-7", "slow": "source-7", "verify": "finding-17", "draft": "verified-17"}
		if !strings.Contains(r.Prompt, want[r.Participant]) || strings.Contains(r.Prompt, "other-42") {
			t.Errorf("unexpected %s handoff %q", r.Participant, r.Prompt)
		}
	})
}

func TestSDKRubricBranches(t *testing.T) {
	t.Parallel()
	report := value.Map{"profile": "custom", "profile_rationale": "API quality", "weights": value.Map{"quality": 100}, "anchors": value.Map{"quality": "100 covers all requirements"}, "alternative_coverage": "compare smallest and redesign"}
	scoring := value.Map{"profile": "custom", "custom_prompt": "score quality"}
	if _, err := alternatives.Rubric(report, scoring); err != nil {
		t.Fatal(err)
	}
	rubric, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	stages := []pilotStage{}
	for id, rating := range map[string]int{"smallest": 60, "alternative": 90} {
		raw, err := json.Marshal(issueSolution(id, id, rating))
		if err != nil {
			t.Fatal(err)
		}
		stages = append(stages, pilotStage{id, "", string(raw)})
	}
	outputs := runStagePilot(t, string(rubric), stages, "alternative", "smallest", "", func(r agents.Request) {
		if !strings.Contains(r.Prompt, "API quality") {
			t.Error("missing rubric")
		}
	})
	var rows []any
	for _, id := range []string{"smallest", "alternative"} {
		row, err := value.Decode([]byte(outputs[id]))
		if err != nil || value.Obj(row)["id"] != id {
			t.Fatal(row, err)
		}
		rows = append(rows, row)
	}
	report["solutions"] = rows
	compared, err := alternatives.Comparison(report, scoring, false)
	if err != nil {
		t.Fatal(err)
	}
	choice, err := alternatives.Choose(compared, value.Map{"enabled": true, "min_score_gap": 10}, value.Map{"mode": "auto", "confident": true, "sensitivity": "stable"})
	if err != nil || choice != "alternative" {
		t.Fatal(choice, err)
	}
	value.Obj(rows[0])["total"] = 100
	if _, err = alternatives.Comparison(report, scoring, false); err == nil {
		t.Fatal("accepted fabricated total")
	}
}

func TestSDKStageReassessesRejectedOutput(t *testing.T) {
	t.Parallel()
	stages := []pilotStage{{"review", "", "reviewed"}, {"slow", "", "unrelated"}, {"verify", "review", "verified"}}
	runStagePilot(t, "input", stages, "slow", "verify", "review", func(r agents.Request) {
		if r.Participant == "verify" && !strings.Contains(r.Prompt, "reviewed") {
			t.Error("reassessment lost original output")
		}
	})
}
