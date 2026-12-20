package tasks

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestReadHistoryAccountingPreservesAcceptedHistories(t *testing.T) {
	t.Parallel()
	for _, test := range historyAccountingCases() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			historyAccountingFixture(t, test.test)
		})
	}
}

func historyAccountingArtifact(t *testing.T, s *Store, ref value.Map) value.Map {
	t.Helper()
	artifact, err := storage.Read(filepath.Join(s.Root, "results", value.String(ref["file"])))
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func historyAccountingRehash(t *testing.T, s *Store, artifact, ref value.Map, prefix string) {
	t.Helper()
	hash := value.MustDigest(artifact)
	ref["file"], ref["hash"] = prefix+hash+".json", hash
	if err := storage.Write(filepath.Join(s.Root, "results", value.String(ref["file"])), artifact); err != nil {
		t.Fatal(err)
	}
}

func historyAccountingRefusal(t *testing.T, s *Store, want string) {
	t.Helper()
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range []*Store{s, {Root: s.Root, Subject: s.Subject}} {
		if _, err := store.Read(); err == nil || want != "" && !strings.Contains(err.Error(), want) {
			t.Fatalf("Read error = %v, want %q", err, want)
		}
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("refusal changed retained manifest or allowances", err)
	}
}

func historyAccountingRecovery(t *testing.T, s *Store, manifest []byte) {
	t.Helper()
	if err := storage.Atomic(s.Manifest(), manifest); err != nil {
		t.Fatal(err)
	}
	for _, store := range []*Store{s, {Root: s.Root, Subject: s.Subject}} {
		if _, err := store.Read(); err != nil {
			t.Fatal("restored evidence did not recover", err)
		}
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || !bytes.Equal(manifest, after) {
		t.Fatal("recovery changed retained manifest or allowances", err)
	}
}

func TestReadHistoryReopensEvidenceAfterSuccessfulRead(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"capture", "acceptance", "primary", "check", "native"} {
		for _, damage := range []string{"change", "delete"} {
			t.Run(target+"/"+damage, func(t *testing.T) {
				t.Parallel()
				s, captures, m := historyAccountingFixture(t, historyAccountingCase{depths: []int{2}, checkedHistory: true})
				manifest, err := os.ReadFile(s.Manifest())
				if err != nil {
					t.Fatal(err)
				}
				entry := value.Obj(value.Obj(m["entries"])[captures[0].Key])
				attempt := value.Obj(value.List(entry["attempts"])[0])
				ref := value.Obj(attempt["acceptance"])
				acceptance := historyAccountingArtifact(t, s, ref)
				path := filepath.Join(s.Root, "results", value.String(ref["file"]))
				switch target {
				case "capture":
					path = filepath.Join(s.Root, "inputs", value.String(value.Obj(attempt["capture"])["file"]))
				case "primary":
					path = filepath.Join(s.Root, "results", value.String(value.Obj(acceptance["result"])["file"]))
				case "check", "native":
					checkRef := value.Obj(value.List(value.Obj(acceptance["go_completion"])["checks"])[0])
					path = filepath.Join(s.Root, "results", value.String(checkRef["file"]))
					if target == "native" {
						check := historyAccountingArtifact(t, s, checkRef)
						path = filepath.Join(filepath.Dir(s.Root), "native-results", value.String(value.Obj(check["native_result"])["file"]))
					}
				}
				original, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if damage == "delete" {
					err = os.Remove(path)
				} else {
					err = storage.Atomic(path, []byte("changed historical evidence"))
				}
				if err != nil {
					t.Fatal(err)
				}
				historyAccountingRefusal(t, s, "")
				if _, err := s.completion(entry); err == nil {
					t.Fatal("standalone completion reused damaged history")
				}
				if err := storage.Atomic(path, original); err != nil {
					t.Fatal(err)
				}
				historyAccountingRecovery(t, s, manifest)
			})
		}
	}
}

func TestReadHistoryRejectsRehashedMalformedAcceptedEvidence(t *testing.T) {
	t.Parallel()
	cases := []struct{ damage, want string }{
		{"acceptance schema", "unsupported or damaged acceptance history"},
		{"acceptance fields", "unsupported or damaged acceptance history"},
		{"acceptance key", "unsupported or damaged acceptance history"},
		{"capture binding", "damaged immutable capture reference"},
		{"primary contract", "damaged original result"},
		{"primary claim", "completion claim or original capture changed"},
		{"primary fingerprint", "completion claim or original capture changed"},
		{"completion claim", "completion claim or original capture changed"},
		{"completion contract", "unsupported or damaged required completion contract"},
		{"check schema", "unsupported or damaged original completion evidence"},
		{"round format", "unsupported or damaged original completion evidence"},
		{"foreign round", "missing or damaged original native receipt reference"},
		{"normalized report", "completion normalized report differs from original"},
		{"native ref", "missing or damaged original native receipt reference"},
		{"native task", "native receipt does not establish terminal assignment evidence"},
		{"native assignment", "native receipt does not establish terminal assignment evidence"},
		{"native cost task", "completion SDK result and cost identities disagree"},
		{"native cost provider", "completion SDK result and cost identities disagree"},
		{"native cost agent", "completion SDK result and cost identities disagree"},
	}
	for _, test := range cases {
		t.Run(test.damage, func(t *testing.T) {
			t.Parallel()
			s, captures, m := historyAccountingFixture(t, historyAccountingCase{depths: []int{1}, checkedHistory: true})
			manifest, err := os.ReadFile(s.Manifest())
			if err != nil {
				t.Fatal(err)
			}
			entry := value.Obj(value.Obj(m["entries"])[captures[0].Key])
			attempt := value.Obj(value.List(entry["attempts"])[0])
			ref := value.Obj(attempt["acceptance"])
			acceptance := historyAccountingArtifact(t, s, ref)
			completion := value.Obj(acceptance["go_completion"])
			checkRef := value.Obj(value.List(completion["checks"])[0])
			check := historyAccountingArtifact(t, s, checkRef)
			var restoreNative func()
			switch test.damage {
			case "acceptance schema":
				acceptance["schema"] = 99
			case "acceptance fields":
				acceptance["extra"] = true
			case "acceptance key":
				acceptance["key"] = strings.Repeat("0", 64)
			case "capture binding":
				value.Obj(acceptance["capture"])["hash"] = strings.Repeat("0", 64)
			case "primary contract", "primary claim", "primary fingerprint":
				primaryRef := value.Obj(acceptance["result"])
				primary := historyAccountingArtifact(t, s, primaryRef)
				if test.damage == "primary contract" {
					primary["contract"] = 99
				} else if test.damage == "primary claim" {
					primary["claim"] = ID()
				} else {
					primary["fingerprint"] = strings.Repeat("0", 64)
					primaryRef["fingerprint"] = primary["fingerprint"]
					completion["fingerprint"] = primary["fingerprint"]
				}
				historyAccountingRehash(t, s, primary, primaryRef, "")
				completion["primary"] = primaryRef["hash"]
			case "completion claim":
				completion["claim"] = ID()
			case "completion contract":
				value.Obj(completion["contract"])["max_checks"] = 0
			case "check schema":
				check["schema"] = 99
			case "round format":
				check["round"] = "invalid"
			case "foreign round":
				check["round"] = ID()
			case "normalized report":
				value.Obj(check["report"])["changed"] = true
			case "native ref":
				value.Obj(check["native_result"])["assignment"] = "foreign"
			default:
				nativeRef := value.Obj(check["native_result"])
				path := filepath.Join(filepath.Dir(s.Root), "native-results", value.String(nativeRef["file"]))
				original, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				authority, err := value.Object(original)
				if err != nil {
					t.Fatal(err)
				}
				result := value.Obj(authority["result"])
				switch test.damage {
				case "native task":
					result["taskId"] = ID()
				case "native assignment":
					authority["assignment"] = "foreign"
				case "native cost task":
					value.Obj(result["cost"])["taskId"] = ID()
				case "native cost provider":
					value.Obj(result["cost"])["provider"] = "foreign"
				case "native cost agent":
					value.Obj(result["cost"])["agent"] = "foreign"
				}
				if err := storage.Write(path, authority); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				nativeRef["hash"] = value.Hash(raw)
				restoreNative = func() {
					if err := storage.Atomic(path, original); err != nil {
						t.Fatal(err)
					}
				}
			}
			historyAccountingRehash(t, s, check, checkRef, "")
			historyAccountingRehash(t, s, acceptance, ref, "acceptance-")
			if err := storage.Write(s.Manifest(), m); err != nil {
				t.Fatal(err)
			}
			historyAccountingRefusal(t, s, test.want)
			if _, err := s.completion(entry); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatal("standalone validation changed", err)
			}
			if restoreNative != nil {
				restoreNative()
			}
			historyAccountingRecovery(t, s, manifest)
		})
	}
}

func TestReadHistoryValidatesWithoutCurrentCompletion(t *testing.T) {
	t.Parallel()
	for _, unfinished := range []bool{false, true} {
		name := "no-current-completion"
		if unfinished {
			name = "unaccepted-attempt-capture"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, captures, m := historyAccountingFixture(t, historyAccountingCase{depths: []int{1}, checkedHistory: true, active: true})
			c := captures[0]
			entry := value.Obj(value.Obj(m["entries"])[c.Key])
			attempts := value.List(entry["attempts"])
			attempt := value.Obj(attempts[0])
			if unfinished {
				attempt = value.Obj(attempts[len(attempts)-1])
			} else {
				report := value.Map{"complete": false, "findings": []any{}}
				original, err := value.Canonical(report)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Finish(context.Background(), c, value.String(value.Obj(entry["claim"])["id"]), original, report, "failed"); err != nil {
					t.Fatal(err)
				}
				current, err := s.Read()
				if err != nil || value.Obj(value.Obj(current["entries"])[c.Key])["go_completion"] != nil {
					t.Fatal("failed primary should have no current completion", err)
				}
			}
			manifest, err := os.ReadFile(s.Manifest())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(s.Root, "inputs", value.String(value.Obj(attempt["capture"])["file"]))
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := storage.Atomic(path, []byte("damaged capture")); err != nil {
				t.Fatal(err)
			}
			historyAccountingRefusal(t, s, "damaged original capture bytes")
			if err := storage.Atomic(path, original); err != nil {
				t.Fatal(err)
			}
			historyAccountingRecovery(t, s, manifest)
		})
	}
}

func TestReadHistoryOverlappingHashesStillValidateLaterAcceptance(t *testing.T) {
	t.Parallel()
	s, captures, m := historyAccountingFixture(t, historyAccountingCase{depths: []int{3}, checkedHistory: true, active: true})
	manifest, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	entry := value.Obj(value.Obj(m["entries"])[captures[0].Key])
	attempt := value.Obj(value.List(entry["attempts"])[2])
	ref := value.Obj(attempt["acceptance"])
	acceptance := historyAccountingArtifact(t, s, ref)
	if !value.Equal(value.Obj(acceptance["go_completion"])["checks"], value.Obj(entry["go_completion"])["checks"]) {
		t.Fatal("active replacement must share the last archived checks")
	}
	value.Obj(acceptance["go_completion"])["claim"] = ID()
	historyAccountingRehash(t, s, acceptance, ref, "acceptance-")
	if err := storage.Write(s.Manifest(), m); err != nil {
		t.Fatal(err)
	}
	historyAccountingRefusal(t, s, "completion claim or original capture changed")
	if _, err := s.completion(entry); err == nil {
		t.Fatal("standalone completion skipped overlapping damaged history")
	}
	historyAccountingRecovery(t, s, manifest)
}

func TestReadHistoryAccountingUnion(t *testing.T) {
	t.Parallel()
	s, captures, m := historyAccountingFixture(t, historyAccountingCase{depths: []int{2}, checkedHistory: true})
	entry := value.Obj(value.Obj(m["entries"])[captures[0].Key])
	var refs []any
	for _, raw := range value.List(entry["attempts"])[:2] {
		attempt := value.Obj(raw)
		if err := s.validateAttemptHistory(entry, attempt); err != nil {
			t.Fatal(err)
		}
		artifact := historyAccountingArtifact(t, s, value.Obj(attempt["acceptance"]))
		refs = append(refs, value.List(value.Obj(artifact["go_completion"])["checks"])...)
	}
	// Repeated refs across historical sets are a pure accounting input, not a
	// fabricated durable acceptance for a different primary/claim.
	for _, test := range []struct {
		historical, current []any
		want                int
	}{
		{nil, nil, 0},
		{nil, []any{refs[0], refs[0]}, 1},
		{[]any{refs[0], refs[0]}, []any{refs[0], refs[1], refs[1]}, 2},
		{refs, nil, 2},
	} {
		var history verifiedReadHistoryChecks
		history.add(test.historical)
		if got := history.withCurrent(test.current); got != test.want {
			t.Fatal("wrong unique charge", got, test.want)
		}
	}
}

func TestReadHistoryKeepsValidationOrder(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"capture", "history", "early status", "claim", "source edits", "current", "project"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			s, captures, m := historyAccountingFixture(t, historyAccountingCase{depths: []int{2}, checkedHistory: true})
			entry := value.Obj(value.Obj(m["entries"])[captures[0].Key])
			attempts := value.List(entry["attempts"])
			first := value.Obj(attempts[0])
			want := ""
			switch stage {
			case "capture":
				value.Obj(first["capture"])["hash"] = "invalid"
				first["acceptance"], first["status"] = nil, "unsupported"
				want = "damaged immutable capture reference"
			case "history":
				first["acceptance"], first["status"], entry["claim"] = nil, "unsupported", "unsupported"
				want = "damaged acceptance history reference"
			case "early status":
				first["status"] = "unsupported"
				value.Obj(attempts[1])["acceptance"] = nil
				want = "unsupported or damaged native attempt disposition"
			case "claim":
				entry["claim"], entry["go_source_edits"] = "unsupported", nil
				want = "damaged native claim"
			case "source edits":
				entry["go_source_edits"] = nil
				value.Obj(entry["go_completion"])["schema"] = 99
				want = "damaged source edit history"
			case "current":
				value.Obj(entry["go_completion"])["schema"] = 99
				m["go_project_executions"] = nil
				want = "unsupported or damaged completion state"
			case "project":
				m["go_project_executions"], m["go_development_reservations"] = nil, nil
				want = "damaged project execution history"
			}
			if err := storage.Write(s.Manifest(), m); err != nil {
				t.Fatal(err)
			}
			historyAccountingRefusal(t, s, want)
		})
	}
}
