package value

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
)

func TestDecodeRejectsNumbersThatCannotBeCanonicalized(t *testing.T) {
	t.Parallel()
	for _, input := range []string{`1e400`, `{"options":{"timeout_seconds":1e400}}`, `{"extensions":{"value":-1e1000}}`, `[{"value":1e9999}]`} {
		if _, err := Decode([]byte(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
	for _, input := range []string{`1e308`, `-1e308`, `1e-1000`, `600.0`, `6e2`, `123456789012345678901234567890`} {
		v, err := Decode([]byte(input))
		if err != nil {
			t.Fatal(input, err)
		}
		if number, ok := v.(json.Number); !ok || string(number) != input {
			t.Fatalf("Decode(%s) = %#v, want the original JSON number", input, v)
		}
		if _, err := Canonical(Clone(v)); err != nil {
			t.Fatal(input, err)
		}
	}
}

func TestIntAcceptsIntegralJSONNotation(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"600", "600.0", "6e2", "60000e-2", "0.0", "-6e2"} {
		want := 600
		if input == "0.0" {
			want = 0
		} else if input == "-6e2" {
			want = -600
		}
		if got := Int(json.Number(input)); got != want {
			t.Errorf("Int(%s) = %d, want %d", input, got, want)
		}
	}
	for _, input := range []string{"0.5", "600.000000000000000001", "1e400", "1e-1000000000", "0e1000000000", "9223372036854775808", "-9223372036854775809", "invalid"} {
		if got := Int(json.Number(input)); got != 0 {
			t.Errorf("Int(%s) = %d, want 0", input, got)
		}
	}
	if strconv.IntSize == 64 {
		if got := Int(json.Number("9007199254740993.0")); int64(got) != 9007199254740993 {
			t.Fatalf("lost integer precision: %d", got)
		}
	}
}

func TestPythonCanonicalIdentities(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	base := Map{"unknown": 1, "nested": Map{"a": 1, "b": 2}, "plan": []any{1, 2}}
	r := Merge(base, Map{"nested": Map{"a": 3}, "plan": []any{}})
	if Int(Obj(r["nested"])["b"]) != 2 || len(List(r["plan"])) != 0 || Int(r["unknown"]) != 1 {
		t.Fatal(r)
	}
	if Int(Obj(base["nested"])["a"]) != 1 {
		t.Fatal("mutated input")
	}
}
