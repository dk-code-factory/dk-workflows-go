package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func synthetic(t *testing.T) (value.Map, audit) {
	t.Helper()
	inv, err := inventory()
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"runtimeModules", "scriptModules", "skills"} {
		for _, raw := range value.List(inv[group]) {
			m := value.Obj(raw)
			if m["status"] == "partial" {
				m["status"] = "verified"
			}
		}
	}
	end := time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC)
	start := end.Add(-14 * 24 * time.Hour)
	seq := 0
	proof := func() string { seq++; return value.Hash([]byte(fmt.Sprint(seq))) }
	a := audit{Start: start, End: end, Inventory: value.MustDigest(inv), Evidence: proof(), Clients: map[string]trial{}, Counts: map[string]int{}}
	for _, k := range incidents {
		a.Counts[k] = 0
	}
	for _, c := range clients.Catalog() {
		tr := trial{}
		for i, name := range stages {
			s := stage{Name: name, At: start.Add(time.Duration(i-5) * time.Hour), Evidence: proof()}
			if name == "release" {
				s.Approval = proof()
			}
			tr.Stages = append(tr.Stages, s)
		}
		for i := range 10 {
			approved, help := 1, i == 0
			tr.Tasks = append(tr.Tasks, task{ID: fmt.Sprintf("%s-%d", c.Language, i), Category: categories[i%len(categories)], Result: "succeeded", At: start, Intervention: &help, Approvals: &approved, Evidence: proof()})
		}
		tr.Uptime = []interval{{start, end, proof()}}
		a.Clients[c.Repository()] = tr
	}
	return inv, a
}
func TestQualificationThresholds(t *testing.T) {
	t.Parallel()
	inv, a := synthetic(t)
	run := func() value.Map { return evaluate(a.End, inv, a, func(string) bool { return true }) }
	r := run()
	if r["thresholds_met"] != true || r["unassisted_success"] != 63 || r["eligible"] != 70 || r["policy_approvals"] != 70 || r["interventions"] != 7 {
		t.Fatal(r)
	}
	repo := clients.Catalog()[0].Repository()
	tr := a.Clients[repo]
	tr.Tasks[1].Result = "blocked"
	tr.Tasks[1].Reason = "awaiting access"
	r = run()
	if r["thresholds_met"] != false || r["eligible"] != 70 || r["unassisted_success"] != 62 || value.Obj(value.Obj(value.Obj(r["repositories"])[repo])["exceptions"])[tr.Tasks[1].ID] == nil {
		t.Fatal(r)
	}
}
func TestQualificationGaps(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"task", "incident", "gap", "receipt", "approval", "missing", "coverage", "future", "order", "intervention", "read"} {
		inv, a := synthetic(t)
		tr := a.Clients[clients.Catalog()[0].Repository()]
		now := a.End
		switch name {
		case "task":
			tr.Tasks[2].ID = tr.Tasks[1].ID
		case "incident":
			a.Counts["lost_work"] = 1
		case "gap":
			tr.Uptime[0].From = a.Start.Add(time.Second)
		case "receipt":
			tr.Tasks[1].Evidence = tr.Tasks[2].Evidence
		case "approval":
			tr.Stages[7].Approval = ""
		case "missing":
			delete(a.Counts, "duplicate")
		case "coverage":
			value.Obj(value.List(inv["skills"])[0])["status"] = "partial"
			a.Inventory = value.MustDigest(inv)
		case "future":
			now = now.Add(-time.Second)
		case "order":
			tr.Stages[1].At = tr.Stages[0].At
		case "intervention":
			tr.Tasks[2].Intervention = nil
		}
		r := evaluate(now, inv, a, func(string) bool { return name != "read" })
		if r["thresholds_met"] != false {
			t.Fatal(name)
		}
	}
}
func TestPrivateAudit(t *testing.T) {
	t.Parallel()
	if m, err := inspect(""); err != nil || m["thresholds_met"] != false {
		t.Fatal(m, err)
	}
	dir := t.TempDir()
	if err := os.Mkdir(dir+"/evidence", 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("incident audit")
	id := value.Hash(data)
	raw, _ := json.Marshal(audit{Evidence: id})
	if err := os.WriteFile(dir+"/audit", raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, body := range [][]byte{data, []byte("changed")} {
		if err := os.WriteFile(dir+"/evidence/"+id, body, 0600); err != nil {
			t.Fatal(err)
		}
		m, err := inspect(dir + "/audit")
		if err != nil || strings.Contains(fmt.Sprint(m["blockers"]), "missing audit evidence") != (string(body) == "changed") {
			t.Fatal(m, err)
		}
	}
}
func TestDuplicateAuditFields(t *testing.T) {
	t.Parallel()
	if uniqueFields([]byte(`{"clients":[{"incidents":{"lost_work":1,"Lost_Work":0}}]}`)) == nil {
		t.Fatal("duplicate incident accepted")
	}
}
