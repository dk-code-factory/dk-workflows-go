package value

import (
	"os"
	"testing"
)

func TestPythonCanonicalIdentities(t *testing.T) {
	b, e := os.ReadFile("testdata/python-canonical.json")
	if e != nil {
		t.Fatal(e)
	}
	v, e := Decode(b)
	if e != nil {
		t.Fatal(e)
	}
	for _, raw := range List(v) {
		m := Obj(raw)
		b, e := Canonical(m["input"])
		if e != nil {
			t.Fatal(e)
		}
		if string(b) != m["canonical"] || Hash(b) != m["digest"] {
			t.Fatalf("canonical mismatch: %s want %s", b, m["canonical"])
		}
	}
}
func TestMergeReplacesListsAndRetainsUnknownFields(t *testing.T) {
	base := Map{"unknown": 1, "nested": Map{"a": 1, "b": 2}, "plan": []any{1, 2}}
	r := Merge(base, Map{"nested": Map{"a": 3}, "plan": []any{}})
	if Int(Obj(r["nested"])["b"]) != 2 || len(List(r["plan"])) != 0 || Int(r["unknown"]) != 1 {
		t.Fatal(r)
	}
	if Int(Obj(base["nested"])["a"]) != 1 {
		t.Fatal("mutated input")
	}
}
