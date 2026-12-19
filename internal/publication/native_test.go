package publication

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type nativePublisher struct {
	journal Journal
	path    string
	sends   int
	gap     bool
}

func (p *nativePublisher) Check(context.Context, value.Map, bool) error { return nil }
func (p *nativePublisher) Send(_ context.Context, op value.Map) (any, error) {
	p.sends++
	result := value.Map{"original": 7}
	if err := p.journal.RetainNativeResult(p.path, op, result); err != nil {
		return nil, err
	}
	if p.gap {
		return nil, errors.New("lost callback return after original native result")
	}
	return result, nil
}
func (p *nativePublisher) Observe(_ context.Context, op value.Map) (any, error) {
	if !value.Equal(op["response"], value.Map{"original": 7}) {
		return nil, errors.New("original result missing")
	}
	return value.Map{"id": 7}, nil
}

func TestInitialNativeResultRecoveryAndRestrictiveProof(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"none", "missing", "newer", "changed", "receipt", "original"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			j := journal(t)
			ctx := context.Background()
			op, err := j.Prepare(ctx, "initial-draft", "initial:o/r:original", value.Map{}, value.Map{})
			if err != nil {
				t.Fatal(err)
			}
			path := value.String(op["operation"])
			p := &nativePublisher{journal: j, path: path, gap: true}
			if _, err = j.Execute(ctx, path, p, false); err == nil {
				t.Fatal("lost gap")
			}
			if _, err = j.Execute(ctx, path, p, true); err != nil {
				t.Fatal(err)
			}
			saved, err := j.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(value.Obj(saved["response"])) != 2 || value.Obj(saved["original_receipt"])["digest"] != value.MustDigest(saved["receipt"]) {
				t.Fatal(saved)
			}
			switch damage {
			case "missing":
				err = os.Remove(path + ".native")
			case "newer", "changed":
				var artifact value.Map
				artifact, err = storage.Read(path + ".native")
				if err == nil {
					if damage == "newer" {
						artifact["version"] = 2
					} else {
						artifact["result"] = value.Map{"original": 8}
					}
					err = storage.Write(path+".native", artifact)
				}
			case "receipt":
				delete(saved, "receipt")
				err = storage.Write(path, saved)
			case "original":
				delete(saved, "original_receipt")
				err = storage.Write(path, saved)
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = j.Execute(ctx, path, p, true)
			if (damage == "none") != (err == nil) || p.sends != 1 {
				t.Fatal("proof regenerated or mutation replayed", damage, p.sends, err)
			}
		})
	}
}

func TestInitialUnsentRetirementCannotRetireNativeIntent(t *testing.T) {
	t.Parallel()
	j := journal(t)
	ctx := context.Background()
	prepared, err := j.Prepare(ctx, "initial-draft", "initial:prepared", value.Map{}, value.Map{})
	if err != nil {
		t.Fatal(err)
	}
	if err = j.RetireUnsentInitialDraft(ctx, value.String(prepared["operation"])); err != nil {
		t.Fatal(err)
	}
	retired, err := j.Load(value.String(prepared["operation"]))
	if err != nil || retired["status"] != "not_applied" || retired["intent"] != nil {
		t.Fatal(retired, err)
	}
	op, err := j.Prepare(ctx, "initial-draft", "initial:pending", value.Map{}, value.Map{})
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	p := &nativePublisher{journal: j, path: path, gap: true}
	if _, err = j.Execute(ctx, path, p, false); err == nil {
		t.Fatal("lost gap")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = j.RetireUnsentInitialDraft(ctx, path); err == nil {
		t.Fatal("retired original dispatched intent")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("pending original changed", err)
	}
}
