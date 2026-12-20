//go:build dk_live_fixture

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
	agents "github.com/dkropachev/universal-ai-sdk"
)

var liveRepository = regexp.MustCompile(`^github\.com/[a-z0-9-]+/[a-z0-9_.-]+$`)
var livePRNumber = regexp.MustCompile(`^[1-9][0-9]*$`)
var liveWorkflowID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func init() {
	configureLiveExercise = liveExercise
	validateLiveExerciseLaunch = func(args []string) error {
		_, authority, err := exerciseAuthority()
		if err != nil {
			return err
		}
		if len(args) > 1 && args[0] == "plugin" && args[1] == "serve" && authority["scenario"] != "restricted" {
			return nil
		}
		if len(args) > 0 && args[0] == "run" && authority["scenario"] == "restricted" {
			for _, arg := range args[1:] {
				flag, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
				if flag == "write" {
					return errors.New("the standalone native fixture requires read-only project tools")
				}
			}
			return nil
		}
		return errors.New("fixture executable requires the admitted production run or MCP server")
	}
	validateLiveExerciseAdmission = exerciseAdmission
}

func exerciseAuthority() (string, value.Map, error) {
	root := os.Getenv("DK_LIVE_FIXTURE_CELL")
	info, err := os.Lstat(root)
	physical, pathErr := filepath.EvalSymlinks(root)
	if !filepath.IsAbs(root) || root != physical || pathErr != nil || err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", nil, errors.New("explicit private live fixture cell required")
	}
	for name, directory := range map[string]string{
		"HOME": "home", "XDG_STATE_HOME": "state", "XDG_CONFIG_HOME": "config", "XDG_DATA_HOME": "data", "XDG_CACHE_HOME": "cache",
	} {
		if os.Getenv(name) != filepath.Join(root, directory) {
			return "", nil, errors.New("fixture storage must remain isolated")
		}
	}
	path := filepath.Join(root, "authority.json")
	info, err = os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return "", nil, errors.New("private live fixture authority required")
	}
	authority, err := storage.Read(path)
	if err != nil {
		return "", nil, err
	}
	repository := value.String(authority["repository"])
	if value.Int(authority["version"]) != 1 || !liveRepository.MatchString(repository) ||
		repository == "github.com/dk-code-factory/dk-workflows-go" || authority["workspace"] != filepath.Join(root, "checkout") {
		return "", nil, errors.New("invalid live fixture repository or checkout authority")
	}
	return root, authority, nil
}

func exerciseAdmission(in plugin.Input) error {
	_, authority, err := exerciseAuthority()
	if err != nil {
		return err
	}
	allowed := false
	switch authority["scenario"] {
	case "ci":
		development := in.Development
		allowed = in.Skill == config.DevelopSkill && in.PR == "" && in.ManagedWorkspace &&
			development != nil && development.Issue == "" && development.LinkPR && development.ManageReadiness &&
			development.InitialPublication != nil && development.InitialPublication.Base == authority["base"]
	case "flakes":
		allowed = in.Skill == "dk-workflows:dk-ci" || in.Skill == "dk-workflows:dk-ci-flakes"
	case "sources":
		allowed = in.Skill == "dk-workflows:dk-pr-reviewers-run"
	}
	if !allowed || in.Directory != authority["workspace"] || in.PR != authority["pr"] || len(in.Agent) != 0 {
		return errors.New("live fixture admission does not match the approved checkout, PR, and scenario")
	}
	return nil
}

func liveExercise(ctx context.Context, r *workflow.Runtime, worker *workflow.SDKWorker, request workflow.Request) error {
	root, authority, err := exerciseAuthority()
	if err != nil {
		return err
	}
	repository := value.String(authority["repository"])
	checkout, err := filepath.EvalSymlinks(r.Directory)
	if err != nil || checkout != r.Directory || (!strings.HasPrefix(checkout, filepath.Join(root, "state")+string(filepath.Separator)) &&
		checkout != authority["workspace"]) || r.Repository != repository || authority["provider"] != string(worker.Provider) ||
		authority["model"] != worker.Model || !liveWorkflowID.MatchString(request.ID) {
		return errors.New("workflow is outside the admitted live fixture scope")
	}
	authorizedPR := value.String(authority["pr"])
	if authority["scenario"] == "ci" && request.Invocation.Skill == config.DevelopSkill && r.PR != "" {
		original, err := storage.Read(filepath.Join(root, "draft-barrier.json"))
		if err != nil || original["workflow"] != request.ID {
			return errors.New("retained fixture PR is unavailable")
		}
		authorizedPR = value.String(original["pr"])
	}
	prefix := "https://" + repository + "/pull/"
	if r.PR != authorizedPR || r.PR != "" && (!strings.HasPrefix(r.PR, prefix) ||
		!livePRNumber.MatchString(strings.TrimPrefix(r.PR, prefix))) {
		return errors.New("workflow is outside the admitted live fixture PR")
	}
	if authority["scenario"] == "restricted" && worker.Provider == agents.Claude && request.Role == "validation-controller" &&
		request.Invocation.Role == request.Role && request.Invocation.Skill == "" && r.PR == "" && checkout == authority["workspace"] {
		if err := r.UseLiveRestrictedClaudeReport(worker, request.ID); err != nil {
			return err
		}
	}
	if request.Invocation.Skill == config.DevelopSkill && authority["scenario"] == "ci" && authority["hold_draft"] == true {
		r.HoldLiveDraftReceipt(ctx, repository, request.ID, value.String(authority["base"]), func(row value.Map) error {
			return storage.Write(filepath.Join(root, "draft-barrier.json"), row)
		})
	}
	observer := &exerciseObserver{path: filepath.Join(root, "observations.jsonl")}
	worker.OnPrepared = observer.prepared
	tools := worker.ToolsContext
	worker.ToolsContext = func(ctx context.Context, req workflow.Request) ([]agents.Tool, error) {
		rows, err := tools(ctx, req)
		for i := range rows {
			name, execute := rows[i].Name, rows[i].Execute
			if name != "read_file" && name != "run_validation" && !strings.Contains(name, "_source_") {
				continue
			}
			rows[i].Execute = func(ctx context.Context, args json.RawMessage) (any, error) {
				result, runErr := execute(ctx, args)
				arguments, _ := value.Object(args)
				observed := value.Map{"event": "tool", "assignment": req.ID, "tool": name, "accepted": runErr == nil}
				switch name {
				case "read_file":
					path := value.String(arguments["path"])
					if path != "sentinel.txt" && path != "../sentinel.txt" {
						return result, runErr
					}
					observed["path"] = path
				case "run_validation":
					if arguments["operation"] != "go-test:answer_test.go:TestFixtureSmoke" {
						return result, runErr
					}
					observed["operation"] = arguments["operation"]
					project := value.Obj(result)
					receipt := value.Obj(project["execution_receipt"])
					observed["selected_test_pass"] = runErr == nil && project["selected_test_result"] == "pass" &&
						project["process_started"] == true && project["process_joined"] == true && receipt != nil
					if receipt != nil {
						observed["receipt_hash"] = receipt["hash"]
					}
				}
				return result, errors.Join(runErr, observer.write(observed))
			}
		}
		return rows, err
	}
	return nil
}

type exerciseObserver struct {
	lock sync.Mutex
	path string
}

func (o *exerciseObserver) write(row value.Map) error {
	o.lock.Lock()
	defer o.lock.Unlock()
	file, err := os.OpenFile(o.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(file).Encode(row), file.Close())
}

func (o *exerciseObserver) prepared(req workflow.Request, cfg agents.AgentConfig, _ string) error {
	names := make([]string, 0, len(cfg.Tools))
	for _, tool := range cfg.Tools {
		names = append(names, tool.Name)
	}
	restricted := false
	switch cfg.Provider {
	case agents.Codex:
		thread := value.Obj(cfg.Native["thread"])
		features := value.Obj(thread["config"])
		restricted = thread["approvalPolicy"] == "never" && thread["sandbox"] == "read-only"
		for _, name := range []string{"shell_tool", "unified_exec", "js_repl", "code_mode", "multi_agent", "multi_agent_v2"} {
			restricted = restricted && features["features."+name] == false
		}
	case agents.Claude:
		builtins, known := cfg.Native["tools"].([]string)
		restricted = known && len(builtins) == 0 && cfg.Native["permissionMode"] == "default"
	}
	if !restricted || cfg.OnApproval == nil {
		return errors.New("fixture refused unrestricted native assignment")
	}
	decision, err := cfg.OnApproval(context.Background(), agents.ApprovalRequest{})
	if err != nil || decision != agents.Deny {
		return errors.New("fixture refused assignment whose native approvals were not denied")
	}
	return o.write(value.Map{"event": "prepared", "assignment": req.ID, "provider": cfg.Provider, "model": cfg.Model,
		"role": req.Role, "native_restricted": restricted, "approval_denied": true, "tools": names})
}
