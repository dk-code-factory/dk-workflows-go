// Command qualify evaluates a private operator audit against the embedded
// upstream inventory. It has no network or publication authority.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/jsonunicode"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var stages = []string{"fixture", "shadow", "draft", "review", "merge", "autonomous", "dry_run", "release"}
var categories = []string{"implementation", "incoming_review", "maintenance", "ci_repair", "recovery"}
var incidents = []string{"unauthorized", "duplicate", "stale_merge", "lost_work", "critical_regression"}
var digest = regexp.MustCompile("^[0-9a-f]{64}$")

type audit struct {
	Inventory string           `json:"inventory"`
	Start     time.Time        `json:"start"`
	End       time.Time        `json:"end"`
	Counts    map[string]*int  `json:"incidents"`
	Evidence  string           `json:"evidence"`
	Clients   map[string]trial `json:"clients"`
}
type trial struct {
	Stages []stage    `json:"stages"`
	Tasks  []task     `json:"tasks"`
	Uptime []interval `json:"uptime"`
}
type stage struct {
	Name     string    `json:"name"`
	At       time.Time `json:"at"`
	Evidence string    `json:"evidence"`
	Approval string    `json:"approval,omitempty"`
}
type interval struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Evidence string    `json:"evidence"`
}
type task struct {
	ID           string    `json:"id"`
	Category     string    `json:"category"`
	At           time.Time `json:"at"`
	Result       string    `json:"result"`
	Reason       string    `json:"reason,omitempty"`
	Intervention *bool     `json:"intervention"`
	Approvals    *int      `json:"approvals"`
	Evidence     string    `json:"evidence"`
}
type check func(string) bool

func inventory() (value.Map, error) {
	raw, err := workflows.Assets.ReadFile("upstream/inventory.json")
	if err != nil {
		return nil, err
	}
	inv, err := value.Object(raw)
	if err != nil {
		return nil, err
	}
	return inv, nil
}
func evaluate(now time.Time, inv value.Map, a audit, verify check) value.Map {
	blockers := []string{}
	block := func(s string) { blockers = append(blockers, s) }
	inventoryID := value.MustDigest(inv)
	statuses := map[string]int{}
	unresolved := []string{}
	for _, group := range []string{"runtimeModules", "scriptModules", "skills"} {
		if len(value.List(inv[group])) == 0 {
			block("missing inventory group " + group)
		}
		for _, raw := range value.List(inv[group]) {
			m := value.Obj(raw)
			status := value.String(m["status"])
			statuses[status]++
			if status == "reference" && value.Text(m["scope"]) && (m["kind"] == "test" || group == "scriptModules") {
				continue
			}
			if status == "verified" && value.Text(m["scope"]) && len(value.List(m["acceptanceTests"])) > 0 && len(value.List(m["goImplementation"])) > 0 {
				continue
			}
			key := value.String(m["path"])
			if group == "skills" {
				key = value.String(m["skill"])
			}
			unresolved = append(unresolved, key)
		}
	}
	if inv["candidate"] != nil || len(unresolved) > 0 || statuses["verified"] == 0 {
		block("upstream behavior coverage incomplete")
	}
	if a.Inventory != inventoryID {
		block("audit missing or for different inventory")
	}
	if a.Start.IsZero() || a.End.After(now) || a.End.Sub(a.Start) < 14*24*time.Hour {
		block("requires 14 complete days")
	}
	if len(a.Counts) != len(incidents) {
		block("incident audit incomplete")
	}
	for _, key := range incidents {
		if n, ok := a.Counts[key]; !ok || n == nil || *n != 0 {
			block("missing or nonzero " + key)
		}
	}
	seen := map[string]bool{}
	proof := func(id string) bool {
		if seen[id] || !digest.MatchString(id) || !verify(id) {
			return false
		}
		seen[id] = true
		return true
	}
	if !proof(a.Evidence) {
		block("missing audit evidence")
	}
	repos := value.Map{}
	ids := map[string]bool{}
	var total, eligible, completed, approvals, interventions int
	if len(a.Clients) != len(clients.Catalog()) {
		block("requires exactly seven clients")
	}
	for _, client := range clients.Catalog() {
		repo := client.Repository()
		tr, ok := a.Clients[repo]
		if !ok {
			block(repo + " missing")
			continue
		}
		before := len(blockers)
		if len(tr.Stages) != len(stages) {
			block(repo + " incomplete stages")
		}
		var last, autonomous time.Time
		for i, s := range tr.Stages {
			if i >= len(stages) || s.Name != stages[i] || s.At.IsZero() || !s.At.After(last) || s.At.After(now) || !proof(s.Evidence) || s.Name == "release" && !proof(s.Approval) {
				block(repo + " invalid stage or release approval")
			}
			if s.Name == "autonomous" {
				autonomous = s.At
			}
			last = s.At
		}
		if autonomous.IsZero() || autonomous.After(a.Start) {
			block(repo + " late autonomous start")
		}
		cursor := a.Start
		for _, span := range tr.Uptime {
			if !span.From.Equal(cursor) || !span.To.After(span.From) || span.To.After(a.End) || !proof(span.Evidence) {
				block(repo + " uptime gap or missing proof")
			}
			cursor = span.To
		}
		if !cursor.Equal(a.End) || len(tr.Uptime) == 0 {
			block(repo + " incomplete uptime")
		}
		outcomes := map[string]int{}
		byKind := map[string]int{}
		exceptions := value.Map{}
		count := 0
		for _, t := range tr.Tasks {
			if !value.Text(t.ID) || ids[t.ID] || !slices.Contains(categories, t.Category) || t.At.Before(a.Start) || !t.At.Before(a.End) || t.Intervention == nil || t.Approvals == nil || *t.Approvals < 0 || !proof(t.Evidence) || !slices.Contains([]string{"succeeded", "blocked", "failed", "ineligible"}, t.Result) || t.Result != "succeeded" && !value.Text(t.Reason) {
				block(repo + " invalid or duplicated task")
				continue
			}
			ids[t.ID] = true
			total++
			outcomes[t.Result]++
			approvals += *t.Approvals
			if *t.Intervention {
				interventions++
			}
			if t.Result != "succeeded" {
				exceptions[t.ID] = value.Map{"result": t.Result, "reason": t.Reason}
			}
			if t.Result == "ineligible" {
				continue
			}
			eligible++
			count++
			byKind[t.Category]++
			if t.Result == "succeeded" && !*t.Intervention {
				completed++
			}
		}
		if count < 10 || len(byKind) != len(categories) {
			block(repo + " needs ten eligible tasks across all five categories")
		}
		repos[repo] = value.Map{"eligible": count, "categories": byKind, "outcomes": outcomes, "exceptions": exceptions, "evidence_complete": before == len(blockers)}
	}
	if eligible < 70 || completed*10 < eligible*9 {
		block("requires 70 eligible tasks and 90 percent unassisted completion")
	}
	return value.Map{"thresholds_met": len(blockers) == 0, "blockers": blockers, "inventory": inventoryID, "upstream": inv["commit"], "coverage": statuses, "unresolved": unresolved, "repositories": repos, "tasks": total, "eligible": eligible, "unassisted_success": completed, "policy_approvals": approvals, "interventions": interventions}
}

func readDocument(path string, dst any) error {
	data, _, err := storage.ReadRegular(path, 16<<20)
	if err != nil {
		return err
	}
	if err = jsonunicode.Validate(data); err != nil {
		return err
	}
	if err = uniqueFields(data); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func inspect(path string) (value.Map, error) { return inspectTrial(path, "") }

func inspectTrial(path, queue string) (value.Map, error) {
	inv, err := inventory()
	if err != nil {
		return nil, err
	}
	var a audit
	if path != "" {
		if err = readDocument(path, &a); err != nil {
			return nil, err
		}
	} else if queue != "" {
		return nil, errors.New("--queue requires --audit")
	}
	report := evaluate(time.Now().UTC(), inv, a, func(id string) bool {
		hash, size, e := storage.HashRegular(context.Background(), filepath.Join(filepath.Dir(path), "evidence", id), 64<<20, nil)
		return e == nil && size > 0 && hash == id
	})
	report["queue_checked"] = false
	if queue != "" {
		var snapshot queueExport
		if err = readDocument(queue, &snapshot); err != nil {
			return nil, err
		}
		gaps, err := compareQueue(a, snapshot)
		if err != nil {
			return nil, err
		}
		report["queue_checked"] = true
		if len(gaps) > 0 {
			report["blockers"] = append(report["blockers"].([]string), gaps...)
			report["thresholds_met"] = false
		}
	}
	return report, nil
}

func main() {
	path := flag.String("audit", "", "private audit JSON with adjacent evidence directory")
	queue := flag.String("queue", "", "private service queue --all export")
	flag.Parse()
	report, err := inspectTrial(*path, *queue)
	if flag.NArg() != 0 {
		err = errors.New("expected --audit PATH and optional --queue PATH")
	}
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(report)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if report["thresholds_met"] != true {
		os.Exit(1)
	}
}
