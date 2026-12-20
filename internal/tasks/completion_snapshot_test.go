package tasks

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCompletionReopensEvidenceAfterSuccessfulRead(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"primary", "check", "native"} {
		for _, damage := range []string{"change", "delete"} {
			t.Run(target+"/"+damage, func(t *testing.T) {
				t.Parallel()
				s, key, entry := completionHistory(t, 1, target != "primary")
				reopened := &Store{Root: s.Root, Subject: s.Subject}
				for _, store := range []*Store{s, reopened} {
					if state, err := store.Completion(key); err != nil || state["outcome"] != "complete" {
						t.Fatal(state, err)
					}
				}
				ref := value.Obj(entry["result"])
				if target != "primary" {
					checks := value.List(value.Obj(entry["go_completion"])["checks"])
					ref = value.Obj(checks[len(checks)-1])
				}
				path := filepath.Join(s.Root, "results", value.String(ref["file"]))
				if target == "native" {
					artifact, err := storage.Read(path)
					if err != nil {
						t.Fatal(err)
					}
					path = filepath.Join(filepath.Dir(s.Root), "native-results", value.String(value.Obj(artifact["native_result"])["task_id"])+".json")
				}
				if damage == "delete" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				} else {
					artifact, err := storage.Read(path)
					if err != nil {
						t.Fatal(err)
					}
					if target == "native" {
						artifact["assignment"] = "another completion round"
					} else {
						artifact["original"] = "changed original"
					}
					if err := storage.Write(path, artifact); err != nil {
						t.Fatal(err)
					}
				}
				before, err := os.ReadFile(s.Manifest())
				if err != nil {
					t.Fatal(err)
				}
				for _, store := range []*Store{s, reopened} {
					if _, err := store.completion(entry); err == nil {
						t.Fatal("completion reused changed evidence")
					}
					if _, err := store.Completion(key); err == nil {
						t.Fatal("public completion reused changed evidence")
					}
					if _, err := store.Read(); err == nil {
						t.Fatal("manifest read reused changed evidence")
					}
				}
				after, err := os.ReadFile(s.Manifest())
				if err != nil || !bytes.Equal(before, after) {
					t.Fatal("refusal changed the manifest", err)
				}
			})
		}
	}
}

func TestCompletionRejectsCompleteOutcomeAfterFailedLastCheck(t *testing.T) {
	t.Parallel()
	s, c := acceptedCompletion(t)
	changed := c
	changed.Checklist = value.Clone(c.Checklist).(value.Map)
	value.Obj(value.List(changed.Checklist["items"])[0])["text"] = "Verify the refreshed applicable requirement"
	if result, err := s.Start(context.Background(), changed, StartOptions{}); err != nil || result["action"] != "recheck" {
		t.Fatal(result, err)
	}
	state, err := s.BeginCompletion(context.Background(), changed)
	if err != nil {
		t.Fatal(err)
	}
	round := value.String(state["round"])
	raw := []byte("completion response could not be parsed")
	receipt := completionNativeFixture(t, s, changed, round, raw)
	if err := s.FailCompletion(context.Background(), changed, round, raw, receipt); err != nil {
		t.Fatal(err)
	}
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	entry := value.Obj(value.Obj(m["entries"])[c.Key])
	state = value.Obj(entry["go_completion"])
	checks := value.List(state["checks"])
	if len(checks) != 2 {
		t.Fatal("lost the earlier successful check", checks)
	}
	// The earlier report still satisfies the refreshed contract. Only the actual
	// last check, whose failed terminal artifact has no report, may decide success.
	first, err := storage.Read(filepath.Join(s.Root, "results", value.String(value.Obj(checks[0])["file"])))
	if err != nil || ValidateChecklistReport(changed.Checklist, value.Obj(first["report"])) != nil {
		t.Fatal("earlier check must remain a valid success", first, err)
	}
	state["outcome"] = "complete"
	delete(state, "round")
	if _, err := s.completion(entry); err == nil {
		t.Fatal("failed final check reused an earlier successful report")
	}
}
