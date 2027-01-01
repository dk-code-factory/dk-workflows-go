package preferences

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPreferenceReceiptRecovery(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"before", "after", "diverged", "damaged", "rolled-back", "completed"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			loc := storage.Locations{Home: t.TempDir()}
			s, err := New(loc, "", "remote:github.com/o/r")
			if err != nil {
				t.Fatal(err)
			}
			proposal, err := s.Prepare(value.Map{"upsert": []any{pref("one")}})
			if err != nil {
				t.Fatal(err)
			}
			const id = "retained-request"
			review := value.Map{"assessment": "reviewed"}
			apply := func() (value.Map, error) {
				reopened, err := New(loc, "", s.Repository)
				if err != nil {
					return nil, err
				}
				return reopened.CommitRequest(t.Context(), id, proposal, review, func() error { return nil })
			}
			// Capture a real verified transaction, then restore the durable files
			// to each possible interruption boundary.
			first, err := apply()
			if err != nil || first["recovered"] != false {
				t.Fatal(first, err)
			}
			path := filepath.Join(filepath.Dir(s.Path), "preference-requests", value.MustDigest(id)+".json")
			data, err := storage.Read(path)
			if err != nil || data["state"] != "verified" {
				t.Fatal(data, err)
			}
			if raw, err := os.ReadFile(path); err != nil || strings.Contains(string(raw), "Use explicit errors") {
				t.Fatal("private catalog text in receipt", err)
			}
			if phase != "completed" && phase != "rolled-back" {
				delete(data, "digest")
				data["state"] = "intent"
				data["digest"] = value.MustDigest(data)
				if phase == "damaged" {
					data["before"] = "changed"
				}
				if err := storage.Write(path, data); err != nil {
					t.Fatal(err)
				}
			}
			switch phase {
			case "before", "rolled-back":
				if err := os.Remove(s.Path); err != nil {
					t.Fatal(err)
				}
			case "diverged":
				different := pref("other")
				different["prompt"] = "Preserve unrelated edit"
				if _, err := s.Commit(t.Context(), value.Map{"revision": 1, "repository": s.Repository, "changes": value.Map{"upsert": []any{different}}}); err != nil {
					t.Fatal(err)
				}
			}
			original, _ := os.Stat(s.Path)
			result, err := apply()
			if phase == "damaged" || phase == "diverged" || phase == "rolled-back" {
				if err == nil || result != nil {
					t.Fatal("unexpected recovery", result)
				}
			} else {
				if err != nil || result["recovered"] != (phase != "before") || !value.Equal(first["confirmation"], result["confirmation"]) {
					t.Fatal(result, err)
				}
				saved, err := storage.Read(path)
				if err != nil || saved["state"] != "verified" {
					t.Fatal(saved, err)
				}
			}
			if phase != "before" {
				current, err := os.Stat(s.Path)
				if original == nil {
					if !os.IsNotExist(err) {
						t.Fatal("recreated rolled back catalog", err)
					}
				} else if err != nil || !os.SameFile(original, current) {
					t.Fatal("unexpected catalog replacement", err)
				}
			}
			review["assessment"] = "other"
			if _, err := apply(); err == nil {
				t.Fatal("changed assessment accepted")
			}
		})
	}
}
