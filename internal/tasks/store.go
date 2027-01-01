package tasks

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Store struct {
	Root    string
	Subject value.Map
}

func New(loc storage.Locations, repository, pr, checkout string) (*Store, error) {
	subject, e := Identity(repository, pr)
	if e != nil {
		return nil, e
	}
	return newSubjectStore(loc, subject, checkout)
}
func NewRepository(loc storage.Locations, repository, checkout string) (*Store, error) {
	subject, e := RepositoryIdentity(repository)
	if e != nil {
		return nil, e
	}
	return newSubjectStore(loc, subject, checkout)
}
func newSubjectStore(loc storage.Locations, subject value.Map, checkout string) (*Store, error) {
	root, e := loc.Path("tasks")
	if e != nil {
		return nil, e
	}
	root = filepath.Join(root, value.MustDigest(subject))
	resolved, e := storage.PrivateRoot(root, checkout)
	if e != nil {
		return nil, e
	}
	return &Store{resolved, subject}, nil
}
func ID() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b[:])
}
func (s *Store) Manifest() string { return filepath.Join(s.Root, "manifest.json") }
func (s *Store) Read() (value.Map, error) {
	if info, err := os.Lstat(filepath.Join(s.Root, "retained")); err == nil {
		if !info.Mode().IsRegular() {
			return nil, errors.New("damaged task history marker")
		}
		data, err := os.ReadFile(filepath.Join(s.Root, "retained"))
		if err != nil {
			return nil, err
		}
		if string(data) != "2\n" {
			return nil, errors.New("unsupported task history marker")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	m, e := storage.Read(s.Manifest())
	if errors.Is(e, os.ErrNotExist) {
		files, err := os.ReadDir(s.Root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, file := range files {
			// Lock acquisition alone is not admission. Any other retained state,
			// including legacy input snapshots, makes absence ambiguous.
			if file.Name() != ".lock" || !file.Type().IsRegular() {
				return nil, errors.New("missing task manifest with retained history; do not reset claims or budgets")
			}
		}
		return value.Map{"contract": Contract, "subject": s.Subject, "entries": value.Map{}, "runs": value.Map{}}, nil
	}
	if e != nil {
		return nil, e
	}
	if !value.Equal(m["contract"], Contract) || !value.Equal(m["subject"], s.Subject) || value.Obj(m["entries"]) == nil || value.Obj(m["runs"]) == nil {
		return nil, errors.New("unsupported or damaged manifest; do not reset retained budgets")
	}
	if err := validateHooks(m); err != nil {
		return nil, err
	}
	for _, raw := range value.Obj(m["runs"]) {
		run := value.Obj(raw)
		if run == nil || value.List(run["cycles"]) == nil {
			return nil, errors.New("damaged retained run allowances")
		}
		for _, field := range []string{"retries", "ci_repairs", "ci_reruns", "review_tasks"} {
			if value.Obj(run[field]) == nil {
				return nil, errors.New("damaged retained budget")
			}
		}
		for _, group := range value.Obj(run["review_tasks"]) {
			if value.Obj(group) == nil {
				return nil, errors.New("damaged retained review task history")
			}
		}
		for _, field := range []string{"retries", "ci_repairs", "ci_reruns"} {
			for _, n := range value.Obj(run[field]) {
				if !value.Equal(n, value.Int(n)) || value.Int(n) < 0 {
					return nil, errors.New("damaged retained consumed allowance")
				}
			}
		}
		if _, err := ReviewBudget(run); err != nil {
			return nil, err
		}
	}
	for key, raw := range value.Obj(m["entries"]) {
		entry := value.Obj(raw)
		if entry == nil || entry["key"] != key || value.List(entry["attempts"]) == nil {
			return nil, errors.New("damaged retained task entry")
		}
		for _, rawAttempt := range value.List(entry["attempts"]) {
			attempt := value.Obj(rawAttempt)
			if err := s.validateAttemptHistory(entry, attempt); err != nil {
				return nil, err
			}
			switch attempt["status"] {
			case "started", "complete", "failed", "incomplete", "interrupted":
			default:
				return nil, errors.New("unsupported or damaged native attempt disposition")
			}
		}
		if claim, exists := entry["claim"]; exists && value.Obj(claim) == nil {
			return nil, errors.New("damaged native claim")
		}
		attempts := value.List(entry["attempts"])
		if len(attempts) > 0 {
			last := value.Obj(attempts[len(attempts)-1])
			claim := value.Obj(entry["claim"])
			if claim != nil {
				for _, field := range []string{"hook_phase", "hook_snapshot", "go_checklist"} {
					if !value.Equal(last[field], claim[field]) {
						return nil, errors.New("active task obligation changed")
					}
				}
			}
			if last["status"] == "started" && claim == nil {
				return nil, errors.New("unfinished native attempt lost its claim; preserve uncertain effects")
			}
			if claim != nil && (last["status"] != "started" || last["id"] != claim["id"] || last["fingerprint"] != claim["fingerprint"] || claim["key"] != key || value.MustDigest(entry["components"]) != claim["fingerprint"]) {
				return nil, errors.New("active native ownership or capture history changed")
			}
		} else if entry["claim"] != nil {
			return nil, errors.New("active native claim has no attempt history")
		}
		if err := s.validateSourceEdits(key, entry); err != nil {
			return nil, err
		}
		if _, err := s.completion(entry); err != nil {
			return nil, err
		}
	}
	if err := s.validateProjectExecutions(m); err != nil {
		return nil, err
	}
	if err := s.validateDevelopmentReservations(m); err != nil {
		return nil, err
	}
	return m, nil
}

// Initialize durably establishes a fresh subject before preparation can retain
// input snapshots. Read remains read-only, and legacy snapshots never establish
// that an absent manifest was safe to recreate.
func (s *Store) Initialize(ctx context.Context) error {
	unlock, err := storage.Lock(ctx, filepath.Join(s.Root, ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	m, err := s.Read()
	if err != nil {
		return err
	}
	if err := s.checkDevelopmentBudget(m); err != nil {
		return err
	}
	if _, err = os.Lstat(s.Manifest()); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = storage.Atomic(filepath.Join(s.Root, "retained"), []byte("2\n")); err != nil {
		return err
	}
	return storage.Write(s.Manifest(), m)
}
func (s *Store) transaction(ctx context.Context, fn func(value.Map) error) error {
	unlock, e := storage.Lock(ctx, filepath.Join(s.Root, ".lock"))
	if e != nil {
		return e
	}
	defer unlock()
	m, e := s.Read()
	if e != nil {
		return e
	}
	if e = s.checkDevelopmentBudget(m); e != nil {
		return e
	}
	if e = fn(m); e != nil {
		return e
	}
	// A lost manifest must never look like an unattempted subject. This marker
	// contains no settings/output; writing it first makes crash recovery fail closed.
	if _, err := os.Lstat(filepath.Join(s.Root, "retained")); errors.Is(err, os.ErrNotExist) {
		if err = storage.Atomic(filepath.Join(s.Root, "retained"), []byte("2\n")); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return storage.Write(s.Manifest(), m)
}
func (s *Store) Saved(entry value.Map) (value.Map, error) {
	ref := value.Obj(entry["result"])
	name := value.String(ref["file"])
	if name == "" || filepath.Base(name) != name {
		return nil, errors.New("missing or damaged result reference")
	}
	p := filepath.Join(s.Root, "results", name)
	resolved, e := filepath.EvalSymlinks(p)
	if e != nil {
		return nil, e
	}
	if resolved != p || filepath.Dir(resolved) != filepath.Join(s.Root, "results") {
		return nil, errors.New("result path escapes retained store")
	}
	m, e := storage.Read(p)
	if e != nil {
		return nil, e
	}
	encoded, ok := m["original"].(string)
	if !ok || strings.ContainsAny(encoded, "\n\r") {
		return nil, errors.New("invalid retained original encoding")
	}
	original, e := base64.StdEncoding.Strict().DecodeString(encoded)
	if e != nil {
		return nil, e
	}
	complete, valid := value.Obj(m["normalized"])["complete"].(bool)
	status := value.String(m["status"])
	if value.MustDigest(m) != ref["hash"] || !value.Equal(m["contract"], Contract) || !value.Text(entry["key"]) || !value.Text(ref["fingerprint"]) || m["key"] != entry["key"] || m["fingerprint"] != ref["fingerprint"] || value.Hash(original) != m["original_sha256"] || !valid || (status == "complete") != complete || (status != "complete" && status != "failed" && status != "incomplete") || complete && len(strings.TrimSpace(string(original))) == 0 {
		return nil, errors.New("damaged original result; retain recovery evidence")
	}
	return m, nil
}

// CompletedNativeReport validates a retained native result for historical
// evidence. It neither admits work nor requires the result to be cacheable.
func (s *Store) CompletedNativeReport(entry value.Map) (value.Map, error) {
	if entry["claim"] != nil || entry["invalidated"] != nil {
		return nil, errors.New("retained native result is not settled")
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return nil, err
	}
	components := value.Obj(entry["components"])
	required, err := NativeRequired(components)
	if err != nil || !required || saved["status"] != "complete" || value.MustDigest(components) != saved["fingerprint"] {
		return nil, errors.New("retained result has no completed native capture")
	}
	if problem := s.savedNativeDiagnostic(Capture{Components: components}, saved); problem != nil {
		return nil, nativeProblem(errors.New("invalid retained native evidence"), problem)
	}
	return saved, nil
}
func (s *Store) Describe(c Capture, entry value.Map) value.Map {
	r := value.Map{"key": c.Key, "reusable": false, "reason": "missing_or_incomplete_result", "unfinished": entry["claim"], "attempts": len(value.List(entry["attempts"]))}
	if entry["claim"] != nil {
		r["reason"] = "unfinished"
		return r
	}
	if entry["invalidated"] != nil {
		r["reason"] = "invalidated"
		return r
	}
	saved, e := s.Saved(entry)
	if e != nil {
		r["reason"] = e.Error()
		return r
	}
	r["result"] = filepath.Join(s.Root, "results", value.String(value.Obj(entry["result"])["file"]))
	if saved["status"] != "complete" {
		if problem := value.Obj(value.Obj(saved["native_execution"])["diagnostic"]); problem != nil {
			r["diagnostic"] = nativeGuidance(problem, c.Key)
		}
		r["reason"] = saved["status"]
		return r
	}
	if saved["fingerprint"] != c.Fingerprint || !value.Equal(entry["components"], c.Components) {
		r["reason"] = "changed_inputs"
		return r
	}
	if problem := s.savedNativeDiagnostic(c, saved); problem != nil {
		r["reason"] = problem["code"]
		r["execution_diagnostic"] = problem
		r["diagnostic"] = nativeGuidance(problem, c.Key)
		return r
	}
	if err := bindManagedChecklist(entry, &c); err != nil {
		r["reason"] = "checklist_stale"
		return r
	}
	if entry["checklist"] != nil || c.TaskContract != nil {
		state, err := s.taskChecks(entry, saved)
		r["analysis_complete"] = true
		r["checklist_complete"] = false
		r["coverage_complete"] = false
		if err != nil || c.Checklist != nil {
			r["reason"] = "checklist_stale"
			return r
		}
		gate := state.gate
		if !value.Equal(gate["contract"], c.TaskContract) {
			r["reason"] = "checklist_refresh_required"
			return r
		}
		accepted := gate["outcome"] == "complete" || gate["outcome"] == "best_effort"
		r["coverage_complete"] = accepted
		r["checklist_complete"] = gate["outcome"] == "complete"
		rounds := value.List(gate["rounds"])
		summary := value.Map{"outcome": gate["outcome"], "complete": r["checklist_complete"], "accepted": accepted, "checks_used": len(rounds), "required": c.TaskContract["required"], "max_checks": c.TaskContract["max_checks"]}
		responses := []any{}
		for _, raw := range rounds {
			if ref := value.Obj(raw)["response"]; ref != nil {
				responses = append(responses, ref)
			}
		}
		summary["responses"] = responses
		summary["pending_round"] = nil
		if gate["outcome"] != nil {
			r["omissions"] = s.checkReply(entry, state, len(rounds)-1)["omissions"]
		}
		if gate["outcome"] == nil {
			summary["pending_round"] = value.Obj(rounds[len(rounds)-1])["id"]
		}
		r["checklist"] = summary
		r["findings"] = state.findings
		if !accepted {
			r["reason"] = "checklist_pending"
			if gate["outcome"] == "failed" {
				r["reason"] = "checklist_failed"
			}
			return r
		}
	}
	if c.Checklist != nil || entry["go_completion"] != nil {
		checks, err := s.completion(entry)
		if err != nil || checks == nil || checks["outcome"] != "complete" || c.Checklist != nil && !value.Equal(checks["contract"], c.Checklist) {
			r["reason"] = "completion_pending"
			return r
		}
	}
	r["coverage_complete"] = true
	if c.Cacheable && saved["cacheable"] == true {
		r["reusable"] = true
		r["reason"] = "reusable"
		if entry["checklist"] == nil {
			r["findings"] = value.Obj(saved["normalized"])["findings"]
		}
	}
	return r
}

// ErrReuseRequired means an admission permits only a proven current result.
var ErrReuseRequired = errors.New("current immutable result unavailable; native work requires separate admission")

type StartOptions struct {
	// ReuseOnly forbids new claims, attempts, recovery or allowance reservations.
	ReuseOnly                 bool
	Run, Cycle, Recover, Head string
	Retry, CIRepair, CIRerun  bool
	// Fresh bypasses a completed result. It never bypasses active claims,
	// recovery checks or retained cycle/retry budgets.
	Fresh   bool
	Refresh bool // Explicit controller reassessment; consumes a new retained cycle.
	// RefreshAttempt pins the terminal attempt when converting a run's retry to
	// a refresh. An independently authorized refresh can leave it empty.
	RefreshAttempt string `json:",omitempty"`
	Limits         value.Map
	// OnceIdentity binds a historical obligation to its governing assignment.
	// The caller namespaces its task ID by run and phase. Source changes do not
	// repeat completed work; returned results are historical, not fresh coverage.
	OnceIdentity string
}

func (s *Store) Start(ctx context.Context, c Capture, o StartOptions) (value.Map, error) {
	if c.assessed != nil {
		return s.startAssessedSDK(ctx, c, o)
	}
	var result value.Map
	if o.OnceIdentity != "" && o.Run == "" {
		return nil, errors.New("historical obligations require a retained run identity")
	}
	if !value.Equal(c.Subject, s.Subject) {
		return nil, errors.New("task belongs to another PR")
	}
	e := s.transaction(ctx, func(m value.Map) error {
		var err error
		descriptor := value.Obj(value.Obj(value.Obj(m["entries"])[c.Key])["managed"])
		if err := s.checkGoverning(ctx, descriptor, c); err != nil {
			return err
		}
		if alternativeKind(descriptor) != "" {
			return errors.New("use managed preparation for assessed tasks")
		}
		result, err = s.stageStart(m, c, o, func() error { return s.reserveBudget(ctx, m, c, o, true) }, s.retainCapture)
		return err
	})
	return result, e
}

// stageStart shares admission between single and atomic batch claims.
// The caller owns the manifest lock, spending ledger and capture writes.
func (s *Store) stageStart(m value.Map, c Capture, o StartOptions, charge func() error, retain func(Capture) (value.Map, error)) (value.Map, error) {
	var result value.Map
	e := func() error {
		entries := value.Obj(m["entries"])
		entry := value.Obj(entries[c.Key])

		if entry == nil {
			entry = value.Map{"key": c.Key, "attempts": []any{}}
			entries[c.Key] = entry
		}
		if managed := value.Obj(entry["managed"]); occurrenceTask(managed) && (managed["run"] != o.Run || o.Cycle != "" || o.Retry || o.CIRepair || o.CIRerun) {
			return errors.New("retained occurrence requires its original run without review or CI budget flags")
		}
		if err := s.guardReassessment(entry, c, o); err != nil {
			return err
		}
		if err := bindHook(m, c, o); err != nil {
			return err
		}
		if entry["claim"] != nil {
			if err := verifyHook(m, entry, c); err != nil {
				return err
			}
			if digest := value.Obj(entry["claim"])["go_checklist"]; digest != nil && digest != value.MustDigest(c.Checklist) {
				return errors.New("active task requires its original managed checklist")
			}
		}
		// New completion-only admission cannot bypass existing recovery gates.
		if entry["invalidated"] != nil && (c.Checklist != nil || entry["go_completion"] != nil) {
			return errors.New("invalidated task needs explicit reassessment; preserve original work")
		}
		if o.OnceIdentity != "" {
			marker := value.Obj(entry["go_reviewer_phase"])
			if _, exists := entry["go_reviewer_phase"]; exists && marker == nil {
				return errors.New("damaged historical assignment")
			}
			if marker != nil && (marker["run"] != o.Run || marker["identity"] != o.OnceIdentity) {
				return errors.New("historical assignment changed; start a new run")
			}
			if marker == nil && (entry["result"] != nil || entry["claim"] != nil || len(value.List(entry["attempts"])) != 0) {
				return errors.New("historical obligation is missing its retained assignment; preserve existing work")
			}
		}
		if c.Checklist != nil {
			if err := ValidateChecklistContract(c.Checklist); err != nil {
				return err
			}
		}
		if entry["result"] != nil {
			saved, err := s.Saved(entry)
			if err != nil {
				return err
			}
			if entry["claim"] == nil && saved["status"] == "complete" {
				if problem := s.savedNativeDiagnostic(Capture{Components: value.Obj(entry["components"])}, saved); problem != nil {
					return nativeProblem(errors.New("invalid retained native evidence; preserve original claims and allowances"), problem)
				}
			}
		}
		if err := bindManagedChecklist(entry, &c); err != nil {
			return err
		}
		if c.TaskContract != nil || entry["checklist"] != nil {
			reply, err := s.prepareTaskChecks(entry, c, o)
			if err != nil {
				return err
			}
			if reply != nil {
				result = reply
				return nil
			}
		}
		if o.ReuseOnly {
			described := s.Describe(c, entry)
			if o.Fresh || o.Refresh || !value.Bool(described["reusable"]) {
				return ErrReuseRequired
			}
			result = value.Merge(described, value.Map{"action": "reuse"})
			return nil
		}
		if c.Checklist != nil && entry["claim"] == nil && entry["result"] != nil {
			saved, err := s.Saved(entry)
			if err != nil {
				return err
			}
			if saved["status"] == "complete" && saved["fingerprint"] == c.Fingerprint && value.Equal(entry["components"], c.Components) {
				checks, err := s.completion(entry)
				if err != nil {
					return err
				}
				if checks == nil {
					checks = value.Map{"schema": 1, "contract": c.Checklist, "fingerprint": c.Fingerprint, "primary": value.Obj(entry["result"])["hash"], "claim": saved["claim"], "checks": []any{}, "outcome": "pending", "round": ID()}
					entry["go_completion"] = checks
				} else if !value.Equal(checks["contract"], c.Checklist) {
					used, err := s.completionUsage(entry, value.List(checks["checks"]))
					if err != nil {
						return err
					}
					if checks["outcome"] != "complete" && checks["outcome"] != "pending" || used >= value.Int(c.Checklist["max_checks"]) {
						return errors.New("completion contract changed with unresolved or exhausted checks")
					}
					checks["contract"], checks["outcome"], checks["round"] = c.Checklist, "pending", ID()
				}
			}
		}
		if o.Refresh {
			if o.Run == "" || o.Cycle == "" || o.Retry || o.Recover != "" {
				return errors.New("refresh requires an existing run and new cycle authorization")
			}
			if o.RefreshAttempt != "" {
				attempts := value.List(entry["attempts"])
				if len(attempts) == 0 {
					return errors.New("retry refresh lost its original terminal attempt")
				}
				last := value.Obj(attempts[len(attempts)-1])
				if last["id"] != o.RefreshAttempt || last["run"] != o.Run || last["result"] != value.Obj(entry["result"])["file"] {
					return errors.New("retry refresh original terminal attempt changed")
				}
			}
			if err := s.validateRefresh(m, entry, c, o.Cycle); err != nil {
				return err
			}
		}
		if entry["claim"] == nil && entry["go_completion"] != nil && !o.Refresh {
			checks, err := s.completion(entry)
			if err != nil {
				return err
			}
			if checks["outcome"] != "complete" {
				historical := o.OnceIdentity != "" && value.Obj(entry["go_reviewer_phase"])["run"] == o.Run && value.Obj(entry["go_reviewer_phase"])["identity"] == o.OnceIdentity
				if !historical && checks["fingerprint"] != c.Fingerprint || !value.Equal(checks["contract"], c.Checklist) {
					return errors.New("completion inputs changed; preserve primary evidence")
				}
				result = value.Map{"action": "recheck", "completion": checks}
				return nil
			}
		}
		if o.OnceIdentity != "" {
			if entry["invalidated"] != nil {
				return errors.New("historical obligation needs explicit recovery; preserve existing evidence")
			}
			if entry["claim"] == nil && entry["result"] != nil {
				saved, err := s.Saved(entry)
				if err != nil {
					return err
				}
				if saved["status"] == "complete" {
					if value.MustDigest(entry["components"]) != saved["fingerprint"] {
						return errors.New("damaged historical capture")
					}
					originalCapture := Capture{Components: value.Obj(entry["components"])}
					if problem := s.savedNativeDiagnostic(originalCapture, saved); problem != nil {
						return nativeProblem(fmt.Errorf("historical evidence invalid: %s", problem["code"]), problem)
					}
					result = value.Map{"action": "once_complete", "result": filepath.Join(s.Root, "results", value.String(value.Obj(entry["result"])["file"]))}
					return nil
				}
			}
		}
		described := s.Describe(c, entry)
		if o.OnceIdentity == "" && value.Bool(described["reusable"]) && !o.Fresh {
			result = value.Merge(described, value.Map{"action": "reuse"})
			return nil
		}
		if entry["claim"] == nil && entry["result"] != nil && entry["invalidated"] == nil {
			if err := s.retainAcceptance(entry); err != nil {
				return err
			}
		}
		if claim := value.Obj(entry["claim"]); claim != nil {
			if err := s.validateStale(claim); err != nil {
				return err
			}
			if claim["id"] != o.Recover {
				result = value.Merge(described, value.Map{"action": "recover_required"})
				return nil
			}
			if value.String(claim["run"]) != o.Run || (claim["fingerprint"] == c.Fingerprint && value.String(claim["cycle"]) != o.Cycle) {
				return errors.New("recovery must retain original run and unchanged-input cycle")
			}
			if value.Obj(value.Obj(entry["components"])["go_external_review"]) != nil {
				if claim["fingerprint"] != c.Fingerprint || !value.Equal(entry["components"], c.Components) {
					return errors.New("active external review requires its original captured work; preserve the claim")
				}
				result = value.Map{"action": "invoke", "claim": claim, "manifest": s.Manifest()}
				return nil
			}
			attempts := value.List(entry["attempts"])
			if len(attempts) == 0 {
				return errors.New("damaged attempt history")
			}
			last := value.Obj(attempts[len(attempts)-1])
			last["status"], last["recovery"], last["finished"] = "interrupted", "explicit recovery by coordinating agent", float64(time.Now().UnixNano())/1e9
			delete(entry, "claim")
		} else if o.Recover != "" {
			return errors.New("recovery id is not active")
		}
		if e := charge(); e != nil {
			return e
		}
		var run, cycle any
		if o.Run != "" {
			run = o.Run
		}
		if o.Cycle != "" {
			cycle = o.Cycle
		}
		captureRef, err := retain(c)
		if err != nil {
			return err
		}
		claim := value.Map{"capture": captureRef, "id": ID(), "key": c.Key, "fingerprint": c.Fingerprint, "cacheable": c.Cacheable, "started": float64(time.Now().UnixNano()) / 1e9, "run": run, "cycle": cycle, "provenance": c.Provenance}
		if c.HookPhase != nil {
			claim["hook_phase"] = value.MustDigest(c.HookPhase["occurrence"])
			claim["hook_snapshot"] = value.MustDigest(c.HookPhase)
		}
		if c.Checklist != nil {
			claim["go_checklist"] = value.MustDigest(c.Checklist)
		}
		if o.OnceIdentity != "" {
			entry["go_reviewer_phase"] = value.Map{"run": o.Run, "identity": o.OnceIdentity}
		}
		if c.TaskContract != nil {
			entry["checklist"] = freshTaskGate(c, value.Obj(entry["result"])["hash"])
		}
		if value.Obj(entry["invalidated"])["ordinary_attempt"] != nil {
			delete(entry, "invalidated")
		}
		entry["claim"] = claim
		entry["components"] = c.Components
		attempt := value.Merge(claim, value.Map{"status": "started"})
		if record := reassessmentRecord(c.Components); record != nil {
			attempt["reassessment_request"] = value.Obj(record["request"])["id"]
		}
		entry["attempts"] = append(value.List(entry["attempts"]), attempt)
		result = value.Map{"action": "invoke", "claim": claim, "manifest": s.Manifest()}
		if c.TaskContract != nil {
			result["checklist"] = c.TaskContract
		}
		return nil
	}()
	return result, e
}
func reserve(m value.Map, c Capture, o StartOptions) error {
	configured := value.Obj(c.Components["options"])["process_limits"]
	ceilings, err := processLimits(configured, o.Limits)
	if err != nil {
		return err
	}
	if o.Run != "" && !value.Text(o.Run) || o.Cycle != "" && !value.Text(o.Cycle) {
		return errors.New("nonempty run and cycle identities required")
	}
	if o.Run == "" {
		if o.Cycle != "" || o.Retry || o.CIRepair || o.CIRerun {
			return errors.New("budgeted work requires a retained run")
		}
		return nil
	}
	runs := value.Obj(m["runs"])
	state := value.Obj(runs[o.Run])
	if state == nil {
		state = value.Map{"cycles": []any{}, "retries": value.Map{}, "ci_repairs": value.Map{}, "ci_reruns": value.Map{}, "review_tasks": value.Map{}, "progress": []any{}}
		runs[o.Run] = state
	}
	prior, err := processLimits(state["limits"])
	if err != nil {
		return err
	}
	ceilings, err = processLimits(ceilings, prior)
	if err != nil {
		return err
	}
	if len(value.List(state["review_allowances"])) > 0 && !value.Equal(ceilings["review_cycles"], prior["review_cycles"]) {
		return errors.New("retain initial review limit after explicit continuation")
	}
	state["limits"] = ceilings
	if o.Cycle != "" {
		found := false
		for _, id := range value.List(state["cycles"]) {
			if id == o.Cycle {
				found = true
			}
		}
		if !found {
			if o.Retry || o.CIRepair || o.CIRerun {
				return errors.New("retry or CI work must retain existing cycle")
			}
			budget, e := ReviewBudget(state)
			if e != nil {
				return e
			}
			if value.Int(budget["remaining"]) == 0 {
				return &budgetError{"review cycle budget exhausted; explicit continuation required"}
			}
			state["cycles"] = append(value.List(state["cycles"]), o.Cycle)
		}
	}
	increment := func(field, key, limit string) error {
		items := value.Obj(state[field])
		if items == nil {
			return errors.New("damaged retained budget")
		}
		used := value.Int(items[key])
		if used >= value.Int(ceilings[limit]) {
			return &budgetError{field + " allowance exhausted"}
		}
		items[key] = used + 1
		return nil
	}
	if o.Retry {
		if o.Cycle == "" {
			return errors.New("retry requires its cycle")
		}
		if e := increment("retries", o.Cycle+":"+c.Key, "retries_per_task"); e != nil {
			return e
		}
	}
	if o.CIRepair {
		cycle := o.Cycle
		if cycle == "" {
			cycle = "0"
		}
		if e := increment("ci_repairs", cycle, "ci_repairs_per_cycle"); e != nil {
			return e
		}
	}
	if o.CIRerun {
		if !value.Text(o.Head) {
			return errors.New("CI rerun requires exact head")
		}
		if e := increment("ci_reruns", o.Head, "ci_reruns_per_head"); e != nil {
			return e
		}
	}
	if o.Cycle != "" && !o.CIRepair && !o.CIRerun {
		tasks := value.Obj(state["review_tasks"])
		group := value.Obj(tasks[o.Cycle])
		if group == nil {
			group = value.Map{}
			tasks[o.Cycle] = group
		}
		if previous, ok := group[c.Key]; ok {
			if previous != c.Fingerprint {
				return errors.New("changed review inputs require a new cycle")
			}
			if !o.Retry && o.Recover == "" {
				return errors.New("same-cycle work requires retry or recovery")
			}
		} else if o.Retry {
			return errors.New("retry requires an original attempt")
		}
		group[c.Key] = c.Fingerprint
	}
	return nil
}
func ReviewBudget(state value.Map) (value.Map, error) {
	cycles := value.List(state["cycles"])
	if cycles == nil {
		return nil, errors.New("missing review cycle history")
	}
	cycleIDs := map[string]bool{}
	for _, raw := range cycles {
		id := value.String(raw)
		if !value.Text(id) || cycleIDs[id] {
			return nil, errors.New("damaged review cycle identity")
		}
		cycleIDs[id] = true
	}
	if raw, ok := state["limits"]; ok && value.Obj(raw) == nil {
		return nil, errors.New("damaged retained limits")
	}
	limits, err := processLimits(state["limits"])
	if err != nil {
		return nil, err
	}
	limit := value.Int(limits["review_cycles"])
	if raw, ok := state["review_allowances"]; ok && value.List(raw) == nil {
		return nil, errors.New("damaged review allowance history")
	}
	seen := map[string]bool{}
	for _, raw := range value.List(state["review_allowances"]) {
		a := value.Obj(raw)
		id := value.String(a["request_id"])
		n := value.Int(a["cycles"])
		if !value.Text(id) || seen[id] || !value.Text(a["authorization"]) || !value.Text(a["source"]) || n < 1 || n > 5 || !value.Equal(a["cycles"], n) || !value.Equal(a["previous_limit"], limit) || !value.Equal(a["cycle_limit"], limit+n) || len(cycles) < limit {
			return nil, errors.New("damaged review allowance history")
		}
		seen[id] = true
		limit += n
	}
	used := len(cycles)
	remaining := limit - used
	if remaining < 0 {
		remaining = 0
	}
	return value.Map{"used": used, "limit": limit, "remaining": remaining}, nil
}
func (s *Store) Finish(ctx context.Context, c Capture, claimID string, original []byte, report value.Map, status string) (value.Map, error) {
	return s.FinishNative(ctx, c, claimID, original, report, status, nil)
}

// RetainStale keeps the returned bytes and terminal receipt for an input change
// without completing or replacing the claim. Explicit recovery still owns any
// future attempt; the original capture and consumed budgets remain unchanged.
func (s *Store) RetainStale(ctx context.Context, c Capture, claimID string, original []byte, report, receipt value.Map) error {
	return s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		claim := value.Obj(entry["claim"])
		if claim["id"] != claimID || claim["fingerprint"] != c.Fingerprint {
			return errors.New("stale result claim changed; preserve original evidence")
		}
		envelope := value.Map{"key": c.Key, "claim": claimID, "fingerprint": c.Fingerprint, "original": base64.StdEncoding.EncodeToString(original), "original_sha256": value.Hash(original), "normalized": report, "native_receipt": receipt, "freshness": "needs-refresh"}
		digest := value.MustDigest(envelope)
		path := filepath.Join(s.Root, "results", digest+".json")
		if old, err := storage.Read(path); err == nil {
			if !value.Equal(old, envelope) {
				return errors.New("immutable stale result collision")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		} else if err = storage.Write(path, envelope); err != nil {
			return err
		}
		claim["stale_result"] = value.Map{"file": digest + ".json", "hash": digest}
		attempts := value.List(entry["attempts"])
		if len(attempts) == 0 {
			return errors.New("damaged retained attempt history")
		}
		value.Obj(attempts[len(attempts)-1])["stale_result"] = claim["stale_result"]
		return nil
	})
}

func (s *Store) validateStale(claim value.Map) error {
	raw, exists := claim["stale_result"]
	if !exists {
		return nil
	}
	ref := value.Obj(raw)
	hash := value.String(ref["hash"])
	if !workflowHash.MatchString(hash) || ref["file"] != hash+".json" {
		return errors.New("damaged stale result reference; preserve original claim")
	}
	saved, err := storage.Read(filepath.Join(s.Root, "results", hash+".json"))
	if err != nil {
		return err
	}
	original, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
	if err != nil || value.MustDigest(saved) != hash || value.Hash(original) != saved["original_sha256"] || saved["key"] != claim["key"] || saved["claim"] != claim["id"] || saved["fingerprint"] != claim["fingerprint"] || saved["freshness"] != "needs-refresh" {
		return errors.New("damaged stale original evidence; preserve original claim")
	}
	return nil
}
func (s *Store) FinishNative(ctx context.Context, c Capture, claimID string, original []byte, report value.Map, status string, evidence []byte) (value.Map, error) {
	return s.FinishWithProgress(ctx, c, claimID, original, report, status, evidence, nil)
}

// FinishWithProgress records an optional progress value in the same manifest
// commit as the terminal result. Replaying a primary never appends it twice.
func (s *Store) FinishWithProgress(ctx context.Context, c Capture, claimID string, original []byte, report value.Map, status string, evidence []byte, progress any) (value.Map, error) {
	if _, err := value.Canonical(progress); err != nil {
		return nil, err
	}
	if status != "complete" && status != "failed" && status != "incomplete" {
		return nil, errors.New("unsupported completion status")
	}
	complete, ok := report["complete"].(bool)
	if !ok || (status == "complete") != complete || complete && !value.Text(string(original)) {
		return nil, errors.New("explicit complete report and nonempty original required")
	}
	if c.Checklist != nil {
		if err := ValidateChecklistContract(c.Checklist); err != nil {
			return nil, err
		}
	}
	var result value.Map
	e := s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		claim := value.Obj(entry["claim"])
		if _, err := s.validateReassessment(entry, c); err != nil {
			return err
		}
		if err := verifyHook(m, entry, c); err != nil {
			return err
		}
		if digest := claim["go_checklist"]; digest != nil && digest != value.MustDigest(c.Checklist) {
			return errors.New("original managed checklist required to finish claim")
		}
		if err := bindManagedChecklist(entry, &c); err != nil {
			return err
		}
		var submission string
		if entry["checklist"] != nil || c.TaskContract != nil {
			gate := value.Obj(entry["checklist"])
			if c.Checklist != nil || entry["go_completion"] != nil || gate == nil || c.TaskContract == nil || !value.Equal(gate["contract"], c.TaskContract) || gate["fingerprint"] != c.Fingerprint || !value.Equal(entry["components"], c.Components) {
				return errors.New("checklist contract or task capture changed")
			}

			if err := validateTaskContract(c.TaskContract); err != nil {
				return err
			}
			if _, ok := report["findings"]; ok && value.List(report["findings"]) == nil {
				return errors.New("invalid primary findings")
			}
			if _, ok := report["checklist"]; ok {
				if err := taskReport(c.TaskContract, report); err != nil {
					return err
				}
			}
			submission = taskSubmission(original, report, status, evidence, progress)
			if claim == nil && gate["initial_submission"] == submission {
				saved, err := s.Saved(entry)
				if err != nil || saved["claim"] != claimID {
					return errors.New("missing original checklist claim")
				}
				state, err := s.taskChecks(entry, saved)
				if err != nil {
					return err
				}
				result = s.checkReply(entry, state, len(value.List(gate["rounds"]))-1)
				return nil
			}
		}
		if claim["id"] != claimID {
			return errors.New("claim absent or owned by another attempt")
		}
		if claim["fingerprint"] != c.Fingerprint {
			return errors.New("inputs changed during execution; preserve claim and explicitly recover")
		}
		if progress != nil {
			if err := s.appendProgress(m, claim, progress); err != nil {
				return err
			}
		}
		var native any
		required, e := NativeRequired(c.Components)
		if e != nil {
			return e
		}
		if required {
			problem := s.assessNative(c.Components, claim, original, evidence)
			var encoded any
			if evidence != nil {
				encoded = base64.StdEncoding.EncodeToString(evidence)
			}
			native = value.Map{"evidence": encoded, "diagnostic": problem, "requested_status": status, "requested_normalized": value.Clone(report)}
			if status == "complete" && problem != nil {
				status = "incomplete"
				complete = false
				report = value.Merge(report, value.Map{"complete": false, "execution_diagnostic": problem})
			}
		}
		if complete && claim != nil {
			if err := validateProseReport(ctx, c, report); err != nil {
				return err
			}
			if err := s.checkGoverning(ctx, value.Obj(entry["managed"]), c); err != nil {
				return err
			}
		}
		if complete && claim != nil && alternativeKind(value.Obj(entry["managed"])) != "" {
			if err := s.validateAssessed(ctx, value.Obj(m["entries"]), entry, c, report, evidence); err != nil {
				return err
			}
		}
		envelope := value.Map{"contract": Contract, "key": c.Key, "fingerprint": c.Fingerprint, "cacheable": claim["cacheable"], "provenance": claim["provenance"], "claim": claimID, "status": status, "original": base64.StdEncoding.EncodeToString(original), "original_sha256": value.Hash(original), "normalized": report}
		if native != nil {
			envelope["native_execution"] = native
		}
		if marker := value.Obj(claim["go_external_review"]); marker != nil {
			envelope["go_external_review"] = marker
		}
		digest := value.MustDigest(envelope)
		filename := digest + ".json"
		path := filepath.Join(s.Root, "results", filename)
		if previous, e := storage.Read(path); e == nil {
			if !value.Equal(previous, envelope) {
				return errors.New("immutable result collision")
			}
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		} else if e = storage.Write(path, envelope); e != nil {
			return e
		}
		entry["result"] = value.Map{"file": filename, "hash": digest, "fingerprint": c.Fingerprint}
		delete(entry, "go_completion")
		accepted := complete
		if complete && c.Checklist != nil {
			parsed, parseErr := completionObject(original)
			accepted = parseErr == nil && value.Equal(parsed["checklist"], report["checklist"]) && ValidateChecklistReport(c.Checklist, report) == nil
			checks := value.Map{"schema": 1, "contract": c.Checklist, "fingerprint": c.Fingerprint, "primary": digest, "claim": claimID, "checks": []any{}, "outcome": "complete"}
			if !accepted {
				used, err := s.completionUsage(entry, nil)
				if err != nil {
					return err
				}
				checks["outcome"] = "failed"
				if used < value.Int(c.Checklist["max_checks"]) {
					checks["outcome"], checks["round"] = "pending", ID()
				}
			}
			entry["go_completion"] = checks
		}
		attempts := value.List(entry["attempts"])
		if len(attempts) == 0 {
			return errors.New("damaged attempt history")
		}
		last := value.Obj(attempts[len(attempts)-1])
		last["status"] = status
		last["result"] = filename
		last["finished"] = float64(time.Now().UnixNano()) / 1e9
		delete(entry, "claim")
		delete(entry, "invalidated")
		if c.TaskContract != nil {
			gate := freshTaskGate(c, digest)
			entry["checklist"] = gate
			if complete {
				gate["initial_submission"] = submission
				if report["checklist"] != nil {
					gate["outcome"] = "complete"
				} else {
					gate["rounds"] = []any{value.Map{"id": ID()}}
				}
				state, err := s.taskChecks(entry, envelope)
				if err != nil {
					return err
				}
				result = s.checkReply(entry, state, len(value.List(gate["rounds"]))-1)
				return nil
			}
		}
		result = value.Map{"status": status, "result": path, "reusable": accepted && c.Cacheable}
		if problem := value.Obj(value.Obj(native)["diagnostic"]); problem != nil {
			result["diagnostic"] = nativeGuidance(problem, c.Key)
		}
		if complete && !accepted {
			result["status"] = "acceptance_pending"
		}
		return nil
	})
	return result, e
}

// CheckContinuation validates an existing task's claim and retained allowances
// without capture, writes or native prerequisites. Start rechecks after capture.
func (s *Store) CheckContinuation(key string, o StartOptions) error {
	m, err := s.Read()
	if err != nil {
		return err
	}
	entry := value.Obj(value.Obj(m["entries"])[key])
	if entry == nil || len(value.List(entry["attempts"])) == 0 {
		return errors.New("missing retained native attempt")
	}
	components := value.Obj(entry["components"])
	if components == nil {
		return errors.New("missing retained capture")
	}
	fingerprint := value.MustDigest(components)
	if claim := value.Obj(entry["claim"]); claim != nil {
		if err := s.validateStale(claim); err != nil {
			return err
		}
		if o.Recover == "" || claim["id"] != o.Recover {
			return errors.New("matching native recovery claim required before prerequisites")
		}
		if value.String(claim["run"]) != o.Run || (claim["fingerprint"] == fingerprint && value.String(claim["cycle"]) != o.Cycle) {
			return errors.New("recovery must retain original run and cycle")
		}
	} else if o.Recover != "" {
		return errors.New("recovery id is not active")
	}
	return s.reserveBudget(context.Background(), m, Capture{Key: key, Fingerprint: fingerprint, Components: components, Subject: s.Subject}, o, false)
}

// ValidateOriginal checks historical evidence without claiming current-input
// coverage. Terminal transport recovery uses it before returning a saved output.
func (s *Store) ValidateOriginal(key string, reference value.Map, expected ...string) error {
	m, err := s.Read()
	if err != nil {
		return err
	}
	entry := value.Obj(value.Obj(m["entries"])[key])
	return s.validateOriginal(entry, reference, expected...)
}

func (s *Store) validateOriginal(entry, reference value.Map, expected ...string) error {
	if entry["checklist"] != nil || entry["invalidated"] != nil {
		return errors.New("retained recovery obligations block original acceptance")
	}
	if entry == nil || reference == nil || !value.Equal(entry["result"], reference) {
		return errors.New("original managed result reference changed")
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return err
	}
	components := value.Obj(entry["components"])
	if components == nil || value.MustDigest(components) != saved["fingerprint"] {
		return errors.New("damaged original managed capture")
	}
	if saved["status"] != "complete" || entry["claim"] != nil {
		return errors.New("original managed task is not complete")
	}
	if checks, err := s.completion(entry); err != nil {
		return err
	} else if checks != nil && checks["outcome"] != "complete" || len(expected) > 0 && expected[0] != "" && (checks == nil || value.MustDigest(checks["contract"]) != expected[0]) {
		return errors.New("required completion evidence is not accepted")
	}
	if problem := s.savedNativeDiagnostic(Capture{Components: components}, saved); problem != nil {
		return nativeProblem(fmt.Errorf("invalid original native evidence: %s", value.String(problem["code"])), problem)
	}
	return nil
}

func (s *Store) AdmissionReference(key string) (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	entry, exists := value.Obj(m["entries"])[key]
	if !exists {
		return value.Map{"absent": true}, nil
	}
	if value.Obj(entry) == nil {
		return nil, errors.New("damaged native entry")
	}
	return value.Map{"hash": value.MustDigest(entry)}, nil
}

// TerminalAttempt validates the original attempt independently of reuse or new
// work. A terminal write can be reconciled without reserving another attempt.
func (s *Store) TerminalAttempt(key, claim string) (value.Map, value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, nil, err
	}
	entry := value.Obj(value.Obj(m["entries"])[key])
	if entry == nil || entry["claim"] != nil {
		return nil, nil, errors.New("native attempt is not terminal")
	}
	if entry["checklist"] != nil || entry["invalidated"] != nil {
		return nil, nil, errors.New("retained recovery obligations block terminal acceptance")
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return nil, nil, err
	}
	if saved["claim"] != claim || claim == "" || value.MustDigest(entry["components"]) != saved["fingerprint"] {
		return nil, nil, errors.New("terminal native ownership or capture changed")
	}
	if problem := s.savedNativeDiagnostic(Capture{Components: value.Obj(entry["components"])}, saved); problem != nil {
		return nil, nil, nativeProblem(fmt.Errorf("invalid terminal native evidence: %s", value.String(problem["code"])), problem)
	}
	return saved, value.Obj(entry["result"]), nil
}
