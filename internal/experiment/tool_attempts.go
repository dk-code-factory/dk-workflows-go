package experiment

import (
	"encoding/json"
	"errors"
	"sync"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// toolAttemptRecorder records SDK dispatch metadata rather than handler calls.
// Its allowlist deliberately excludes raw arguments, outputs and arbitrary
// handler errors. A schema-validation error is safe only because the SDK emits
// its public contract description without argument values.
type toolAttemptRecorder struct {
	mu      sync.Mutex
	path    string
	rows    []value.Map
	err     error
	onError func()
}

func (r *toolAttemptRecorder) observe(request workflow.Request, event agents.Event) {
	if event.Type != "tool.call" && event.Type != "tool.result" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var data struct {
		CallID string `json:"callId"`
		Name   string `json:"name"`
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if json.Unmarshal(event.Data, &data) != nil || data.CallID == "" || len(data.CallID) > 128 || data.Name == "" || len(data.Name) > 128 {
		r.fail(errors.New("SDK tool event lacks bounded diagnostic metadata; use the SDK tool-diagnostics binding"))
		return
	}
	valid := event.Type == "tool.call" && data.Status == "started"
	if event.Type == "tool.result" {
		switch data.Status {
		case "succeeded", "invalid_arguments", "handler_error", "canceled":
			valid = true
		}
	}
	if !valid || len(data.Error) > 1024 {
		r.fail(errors.New("SDK tool event has unsupported diagnostic metadata"))
		return
	}
	row := value.Map{"stage": request.ID, "event": event.Type, "call_id": data.CallID, "name": data.Name, "status": data.Status}
	if data.Status == "invalid_arguments" && data.Error != "" {
		row["error"] = data.Error
	}
	r.rows = append(r.rows, row)
	r.fail(storage.Write(r.path, r.rows))
}

func (r *toolAttemptRecorder) fail(err error) {
	if r.err == nil && err != nil {
		r.err = err
		if r.onError != nil {
			r.onError()
		}
	}
}

func (r *toolAttemptRecorder) snapshot() ([]value.Map, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]value.Map{}, r.rows...), r.err
}
