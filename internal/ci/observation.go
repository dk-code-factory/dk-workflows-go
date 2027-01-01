// Package ci implements pinned check decisions and retained observation windows.
package ci

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Options struct {
	Timeout, Extension time.Duration
	RetryDenied        bool
	Rerun              string
	Journal            publication.Journal
	Clock              func() time.Time
}
type Observation struct {
	Path, PR, Head string
	State, Current value.Map
	clock          func() time.Time
	unlock         func()
}

func number(v any) (float64, bool) {
	var n float64
	var e error
	switch v := v.(type) {
	case json.Number:
		n, e = v.Float64()
	case float64:
		n = v
	case int:
		n = float64(v)
	case int64:
		n = float64(v)
	default:
		return 0, false
	}
	return n, e == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}
func ValidateWindow(m value.Map) error {
	started, a := number(m["started"])
	deadline, b := number(m["deadline"])
	window, c := number(m["window_seconds"])
	extension, d := number(m["extension_seconds"])
	extensions, e := number(m["extensions"])
	_, pr := m["pr"].(string)
	_, head := m["head"].(string)
	if m == nil || !pr || !head || !a || !b || !c || !d || !e || window < 0 || extension < 0 || (extensions != 0 && extensions != 1) || deadline != started+window+extensions*extension || value.List(m["events"]) == nil {
		return errors.New("CI observation deadline evidence is missing or corrupt; restore it without resetting")
	}
	if raw, present := m["round"]; present {
		return validateRound(value.Obj(raw))
	}
	return nil
}
func Open(loc storage.Locations, checkout, pr, head string, options Options) (*Observation, error) {
	u, e := url.Parse(pr)
	if e != nil {
		return nil, e
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 {
		return nil, errors.New("canonical PR URL required for CI observation")
	}
	subject, e := tasks.Identity(u.Host+"/"+parts[0]+"/"+parts[1], pr)
	if e != nil {
		return nil, e
	}
	identity := value.String(subject["pr"])
	if options.Timeout < 0 || options.Extension < 0 {
		return nil, errors.New("invalid CI observation duration")
	}
	root, e := loc.Path("ci")
	if e != nil {
		return nil, e
	}
	parts = strings.Split(strings.TrimPrefix(identity, "https://"), "/")
	path := filepath.Join(root, parts[0], parts[1], parts[2], "ci-observations", "pr-"+parts[4]+".json")
	if checkout != "" {
		if e = storage.Outside(path, checkout); e != nil {
			return nil, e
		}
	}
	unlock, e := storage.TryLock(strings.TrimSuffix(path, ".json") + ".observer.lock")
	if e != nil {
		return nil, fmt.Errorf("CI observation already owned or unavailable: %w", e)
	}
	failed := true
	defer func() {
		if failed {
			unlock()
		}
	}()
	state, e := storage.Read(path)
	if errors.Is(e, os.ErrNotExist) {
		state = value.Map{"observation_version": 1, "history": []any{}}
	} else if e != nil {
		return nil, e
	}
	if !value.Equal(state["observation_version"], 1) || value.List(state["history"]) == nil {
		return nil, errors.New("unsupported or malformed CI observation state")
	}
	history := value.List(state["history"])
	previous := value.Obj(state["current"])
	if len(history) > 0 && previous == nil {
		return nil, errors.New("CI observation history incomplete; restore without resetting")
	}
	windows := append(append([]any{}, history...), []any{}...)
	if previous != nil {
		windows = append(windows, previous)
	}
	for _, w := range windows {
		if e = ValidateWindow(value.Obj(w)); e != nil {
			return nil, e
		}
	}
	var rerun any
	var runID string
	var newAttempt int
	if options.Rerun != "" {
		operation, e := options.Journal.Load(options.Rerun)
		if e != nil {
			return nil, e
		}
		request := value.Obj(operation["request"])
		receipt := value.Obj(operation["receipt"])
		approved := value.Obj(request["approved"])
		attempt, ok := number(receipt["attempt"])
		old, oldOK := number(approved["attempt"])
		if operation["status"] != "verified" || request["kind"] != "ci-rerun" || request["target"] != identity || receipt["head"] != head || approved["head"] != head || !ok || !oldOK || attempt != old+1 || scalar(receipt["run_id"]) != scalar(approved["run_id"]) || scalar(receipt["run_id"]) == "" {
			return nil, errors.New("CI window requires a verified new-head rerun receipt")
		}
		runID = scalar(receipt["run_id"])
		newAttempt = int(attempt)
		run, err := strconv.Atoi(runID)
		if err != nil || run < 1 || strconv.Itoa(run) != runID || newAttempt < 2 || float64(newAttempt) != attempt {
			return nil, errors.New("invalid CI rerun identity")
		}
		rerun = value.MustDigest(value.Map{"pr": identity, "head": head, "run_id": scalar(receipt["run_id"]), "attempt": receipt["attempt"]})
	}
	var selected value.Map
	var selectedIndex int
	for i, w := range windows {
		if m := value.Obj(w); m["head"] == head {
			selected, selectedIndex = m, i
		}
	}
	if selected["permission_denied"] != nil && !options.RetryDenied {
		return nil, errors.New("CI access was denied, repair access and explicitly retry denied observation")
	}
	var inherited value.Map
	if rerun != nil && selected != nil && !value.Equal(selected["rerun"], rerun) {
		for _, w := range windows {
			m := value.Obj(w)
			if m["head"] == head && value.Equal(m["rerun"], rerun) {
				return nil, errors.New("CI rerun receipt already observed; cannot reset deadline")
			}
		}
		inherited = selected
		selected = nil
	}
	clock := options.Clock
	if clock == nil {
		clock = time.Now
	}
	if selected == nil {
		if previous != nil {
			history = append(history, previous)
		}
		now := float64(clock().UnixNano()) / 1e9
		selected = value.Map{"pr": identity, "head": head, "rerun": rerun, "started": now, "deadline": now + options.Timeout.Seconds(), "window_seconds": options.Timeout.Seconds(), "extension_seconds": options.Extension.Seconds(), "extensions": 0, "attempts": nil, "events": []any{}}
		if rerun != nil {
			round := value.Map{"version": 2, "attempts": value.Map{}, "required": value.Map{}}
			if inherited["round"] != nil {
				round = value.Clone(inherited["round"]).(value.Map)
				if value.Equal(round["version"], 1) {
					if err := upgradeRoundKeys(round, value.Obj(inherited["last_result"])); err != nil {
						return nil, err
					}
				}
			}
			attempts := value.Obj(round["attempts"])
			if value.Int(attempts[runID]) >= newAttempt {
				return nil, errors.New("CI rerun attempt already observed")
			}
			attempts[runID] = newAttempt
			round["terminal"], round["repair_allowed"], round["successful"] = false, false, false
			selected["round"] = round
		}
	} else {
		if selectedIndex < len(history) {
			history = append(history[:selectedIndex], history[selectedIndex+1:]...)
			history = append(history, previous)
		}
		selected = value.Clone(selected).(value.Map)
		if selected["pr"] != identity {
			return nil, errors.New("CI observation PR identity changed")
		}
	}
	if options.RetryDenied {
		delete(selected, "permission_denied")
	}
	state["current"], state["history"] = selected, history
	o := &Observation{path, identity, head, state, selected, clock, unlock}
	if e = storage.Write(path, state); e != nil {
		return nil, e
	}
	failed = false
	return o, nil
}
func scalar(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if n, ok := number(v); ok {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return ""
}
func (o *Observation) Close() {
	if o.unlock != nil {
		o.unlock()
		o.unlock = nil
	}
}
func (o *Observation) Denied() error {
	if o.unlock == nil {
		return errors.New("CI observation is closed")
	}
	o.Current["permission_denied"] = value.Map{"at": float64(o.clock().UnixNano()) / 1e9, "reason": "native GitHub access denied"}
	return storage.Write(o.Path, o.State)
}
func (o *Observation) Update(result value.Map, progress func(value.Map)) (value.Map, error) {
	if o.unlock == nil {
		return nil, errors.New("CI observation is closed")
	}
	if result["head"] != o.Head {
		return nil, errors.New("CI observation head differs")
	}
	if result["round_version"] != nil || o.Current["round"] != nil {
		if err := o.updateRound(result); err != nil {
			return nil, err
		}
	}
	now := float64(o.clock().UnixNano()) / 1e9
	attempts := []any{}
	for _, raw := range value.List(result["checks"]) {
		check := value.Obj(raw)
		m := value.Map{}
		for _, k := range []string{"name", "workflow", "link", "startedAt", "run_id", "attempt", "job_attempt", "job_id", "check_run_id", "status_id"} {
			m[k] = check[k]
		}
		attempts = append(attempts, m)
	}
	sort.SliceStable(attempts, func(i, j int) bool {
		a, b := value.Obj(attempts[i]), value.Obj(attempts[j])
		if scalar(a["name"]) == scalar(b["name"]) {
			return scalar(a["link"]) < scalar(b["link"])
		}
		return scalar(a["name"]) < scalar(b["name"])
	})
	if o.Current["attempts"] == nil {
		o.Current["attempts"] = attempts
		o.Current["id"] = value.MustDigest(value.Map{"pr": o.PR, "head": o.Head, "rerun": o.Current["rerun"], "attempts": attempts})
	}
	o.Current["latest_attempts"], o.Current["last_result"] = attempts, result
	deadline, _ := number(o.Current["deadline"])
	extension, _ := number(o.Current["extension_seconds"])
	var event value.Map
	if result["result"] == "pending" && now >= deadline && value.Int(o.Current["extensions"]) == 0 && extension > 0 {
		deadline += extension
		o.Current["deadline"], o.Current["extensions"] = deadline, 1
		event = value.Map{"event": "ci_deadline_extended", "observation_id": o.Current["id"], "head": o.Head, "deadline": deadline, "timestamp": now}
		o.Current["events"] = append(value.List(o.Current["events"]), event)
	}
	if e := storage.Write(o.Path, o.State); e != nil {
		return nil, e
	}
	if event != nil && progress != nil {
		progress(event)
	}
	started, _ := number(o.Current["started"])
	return value.Map{"elapsed_seconds": math.Round((now-started)*10) / 10, "remaining_seconds": math.Max(0, deadline-now), "extensions": o.Current["extensions"], "observation_id": o.Current["id"], "deadline": deadline}, nil
}
