package experiment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// importedPrefix is an explicit local experiment fixture, not a runtime resume
// protocol. It never enters the fresh receipt ledger or submits model work.
type importedPrefix struct {
	stages    []workflow.Outcome
	model     string
	coverage  map[string]map[string]map[int]bool
	reference value.Map
	contracts map[string]string
}

var executableContract struct {
	once sync.Once
	hash string
	err  error
}

func requestFingerprint(request workflow.Request, cfg agents.AgentConfig, prompt string, snapshot value.Map) (string, error) {
	executableContract.once.Do(func() {
		var path string
		path, executableContract.err = os.Executable()
		if executableContract.err == nil {
			var data []byte
			data, executableContract.err = os.ReadFile(path)
			if executableContract.err == nil {
				executableContract.hash = value.Hash(data)
			}
		}
	})
	if executableContract.err != nil {
		return "", executableContract.err
	}
	// Executable identity binds Go handler behavior and the SDK's pinned native
	// versions, not only tool names. Different checkouts of the same pinned tree
	// have different absolute directories; nothing else is normalized.
	cfg.Directory = "pinned-checkout:" + value.String(snapshot["head"])
	return value.Digest(value.Map{"schema": "local-pr-leaf-v1", "executable_sha256": executableContract.hash, "snapshot_fingerprint": snapshot["fingerprint"], "request": request, "prompt": prompt, "agent": cfg, "billing": string(cfg.Billing), "approval_policy": "deny"})
}

func snapshotEvidence(snapshot value.Map) map[string]any {
	metadata := value.Map{"title": snapshot["title"], "body": snapshot["body"], "head": snapshot["head"], "base": snapshot["base"], "guidance": snapshot["guidance"], "changed_paths": snapshot["changed_paths"], "route": value.String(snapshot["route"])}
	return map[string]any{"metadata": metadata, "diff": snapshot["diff"], "feedback": FeedbackProjection(value.Obj(snapshot["conversation"]))}
}

func singleModel(result agents.Result, model string) bool {
	return len(result.Cost.Models) == 1 && result.Cost.Models[0].Model == model && model != ""
}

func snapshotIdentity(snapshot value.Map) bool {
	copy := value.Clone(snapshot).(value.Map)
	fingerprint := value.String(copy["fingerprint"])
	delete(copy, "fingerprint")
	if fingerprint == "" || !value.Text(snapshot["head"]) {
		return false
	}
	if value.MustDigest(copy) == fingerprint {
		return true
	}
	// Prepare's original snapshot format hashed the typed Pull struct before
	// JSON persisted it. Preserve its declaration order to verify that legacy
	// digest after decoding; otherwise a sorted map produces a different hash.
	if raw := value.Obj(copy["pr"]); raw != nil {
		encoded, err := json.Marshal(raw)
		var pull github.Pull
		if err == nil && json.Unmarshal(encoded, &pull) == nil {
			copy["pr"] = pull
			return value.MustDigest(copy) == fingerprint
		}
	}
	return false
}

func loadPrefix(options Options, snapshot value.Map) (*importedPrefix, error) {
	if options.Mode != "go" || !options.Paged || value.String(snapshot["route"]) != "own_pr" || !snapshotIdentity(snapshot) {
		return nil, errors.New("prefix import requires Go scheduling, paged evidence and an intact owned snapshot")
	}
	path, err := filepath.Abs(options.Prefix)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var source Run
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&source); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, errors.New("prefix source must contain exactly one JSON result")
	}
	if !source.Complete || source.Error != "" || source.RemoteMutations != 0 || source.Route != "own_pr" || source.Options.Number != options.Number || source.Options.Provider != options.Provider || source.Options.Mode != "go" || !source.Options.Paged || source.Options.Prefix != "" || source.Options.Handoffs || source.Snapshot != value.String(snapshot["fingerprint"]) || len(source.Stages) < 2 {
		return nil, errors.New("prefix source does not match the complete unoptimized baseline")
	}
	sourceSnapshot, err := storage.Read(filepath.Join(source.Options.Root, "snapshots", strconv.Itoa(options.Number)+".json"))
	if err != nil || !snapshotIdentity(sourceSnapshot) || !value.Equal(snapshot, sourceSnapshot) {
		return nil, errors.New("prefix source snapshot/head differ from current pinned evidence")
	}
	imported := &importedPrefix{coverage: map[string]map[string]map[int]bool{}, contracts: source.RequestContracts}
	receiptIDs := []any{}
	reportDigests := []any{}
	for n, stage := range source.Stages[:2] {
		id := fmt.Sprintf("experiment/%d", n)
		if source.RequestContracts[id] == "" || source.Options.Model == "" {
			return nil, errors.New("prefix lacks an originally captured explicit-model request contract")
		}
		if stage.ID != id || !stage.Complete || stage.Error != "" || !value.Bool(stage.Report["complete"]) || stage.Evidence == "" || stage.Reused {
			return nil, errors.New("prefix stage must be an original complete read-only outcome")
		}
		var receipt *agents.Result
		for _, raw := range source.Receipts {
			if raw["stage"] != id {
				continue
			}
			if receipt != nil {
				return nil, errors.New("duplicate prefix receipt")
			}
			encoded, err := json.Marshal(raw["result"])
			if err != nil {
				return nil, err
			}
			receipt = &agents.Result{}
			if err := json.Unmarshal(encoded, receipt); err != nil {
				return nil, err
			}
		}
		if receipt == nil || receipt.TaskID != stage.Evidence || receipt.Cost.TaskID != receipt.TaskID || receipt.Cost.RunID == "" || receipt.Cost.Status != "completed" || string(receipt.Provider) != options.Provider || receipt.Cost.Provider != receipt.Provider || receipt.Cost.Billing != agents.Subscription || len(receipt.Cost.Models) != 1 {
			return nil, errors.New("prefix needs a matching successful native subscription receipt")
		}
		if n == 0 {
			imported.model = receipt.Cost.Models[0].Model
		}
		if !singleModel(*receipt, imported.model) || source.Options.Model != imported.model || (options.Provider == "codex" && !strings.HasPrefix(imported.model, "gpt-") && !strings.HasPrefix(imported.model, "codex-")) || (options.Provider == "claude" && !strings.HasPrefix(imported.model, "claude-")) {
			return nil, errors.New("prefix receipts must agree on the actual provider model")
		}
		original, err := workflow.DecodeReport(receipt.Text)
		if err != nil || !value.Equal(original, stage.Report) {
			return nil, errors.New("prefix outcome differs from original native report")
		}
		stage.Reused = true
		stage.Accepted = false
		stage.Original = nil
		stage.NativeReceipt = nil
		imported.stages = append(imported.stages, stage)
		receiptIDs = append(receiptIDs, receipt.TaskID)
		reportDigests = append(reportDigests, value.MustDigest(stage.Report))
		imported.coverage[id] = map[string]map[int]bool{}
	}
	if receiptIDs[0] == receiptIDs[1] {
		return nil, errors.New("prefix native messages must have distinct receipts")
	}
	for _, tool := range source.Tools {
		id := value.String(tool["stage"])
		if imported.coverage[id] == nil {
			continue
		}
		switch tool["name"] {
		case "read_file", "list_files", "search_file":
		case "read_evidence":
			if tool["rejected"] == true {
				continue
			}
			args := value.Obj(tool["input"])
			page, present := args["page"]
			if !present {
				continue
			}
			kind := value.String(args["kind"])
			if imported.coverage[id][kind] == nil {
				imported.coverage[id][kind] = map[int]bool{}
			}
			imported.coverage[id][kind][value.Int(page)] = true
		default:
			return nil, errors.New("prefix used a tool outside the read-only baseline contract")
		}
	}
	for id, kinds := range imported.coverage {
		actual := value.Obj(source.Coverage[id])
		if len(actual) != len(kinds) {
			return nil, errors.New("prefix coverage differs from recorded page deliveries")
		}
		for kind, pages := range kinds {
			if value.Int(actual[kind]) != len(pages) {
				return nil, errors.New("prefix coverage differs from recorded page deliveries")
			}
		}
	}
	if err := imported.restoreCoverage(newEvidenceReader(snapshotEvidence(snapshot))); err != nil {
		return nil, err
	}
	imported.reference = value.Map{"path": path, "sha256": value.Hash(data), "snapshot_fingerprint": source.Snapshot, "head": snapshot["head"], "provider": options.Provider, "model": imported.model, "stage_ids": []any{"experiment/0", "experiment/1"}, "receipt_ids": receiptIDs, "report_digests": reportDigests, "imported_receipt_charges": 0, "note": "imported read-only prefix; original receipts referenced only, never recharged"}
	return imported, nil
}

func (p *importedPrefix) restoreCoverage(reader *evidenceReader) error {
	for id, kinds := range p.coverage {
		for kind, pages := range kinds {
			data, ok := reader.data[kind]
			if kind == "local_patch" {
				data, ok = "", true // Both prefix stages ran before any local edits.
			}
			if !ok {
				return errors.New("prefix has unknown evidence kind")
			}
			current, err := evidencePages(data)
			if err != nil {
				return err
			}
			for index := range pages {
				if index < 0 || index >= len(current) {
					return errors.New("prefix evidence page is out of range")
				}
			}
		}
		reader.read[id] = kinds
	}
	return reader.validate("experiment/0")
}

type prefixWorker struct {
	next     *workflow.SDKWorker
	prefix   *importedPrefix
	snapshot value.Map
}

func (w *prefixWorker) Execute(ctx context.Context, request workflow.Request) (workflow.Outcome, error) {
	for _, stage := range w.prefix.stages {
		if request.ID == stage.ID {
			if err := ctx.Err(); err != nil {
				return workflow.Outcome{ID: request.ID}, err
			}
			cfg, prompt, err := w.next.Prepare(ctx, request)
			if err != nil {
				return workflow.Outcome{ID: request.ID}, err
			}
			hash, err := requestFingerprint(request, cfg, prompt, w.snapshot)
			if err != nil || hash != w.prefix.contracts[request.ID] {
				return workflow.Outcome{ID: request.ID}, errors.New("imported prefix request/native contract differs from current leaf")
			}
			if w.next.OnPrepared != nil {
				if err := w.next.OnPrepared(request, cfg, prompt); err != nil {
					return workflow.Outcome{ID: request.ID}, err
				}
			}
			if request.Validate != nil {
				if err := request.Validate(stage.Report); err != nil {
					return workflow.Outcome{ID: request.ID}, err
				}
			}
			return stage, nil
		}
	}
	return w.next.Execute(ctx, request)
}
