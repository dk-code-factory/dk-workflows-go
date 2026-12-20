package value

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"
)

type normalizationMap map[string]any
type normalizationList []any
type normalizationBytes []byte
type normalizationKey string

type normalizationMarshaledMap map[string]any

func (normalizationMarshaledMap) MarshalJSON() ([]byte, error) {
	return []byte(`"map-marshaler"`), nil
}

type normalizationMarshaledList []any

func (normalizationMarshaledList) MarshalJSON() ([]byte, error) {
	return []byte(`"list-marshaler"`), nil
}

type normalizationMarshaledStruct struct{ Fail bool }

func (v normalizationMarshaledStruct) MarshalJSON() ([]byte, error) {
	if v.Fail {
		return nil, errors.New("custom marshal failure")
	}
	return []byte(`{"custom":1.0,"text":"é"}`), nil
}

func TestNormalizeContainersMatchesReference(t *testing.T) {
	t.Parallel()
	var nilMap Map
	var nilList []any
	var nilBytes []byte
	var nilPointer *Map
	pointerMap := Map{"number": json.Number("6e2"), "list": []any{1.0, nilMap}}
	marshaledMap := normalizationMarshaledMap{"number": 1.0}
	marshaledList := normalizationMarshaledList{1.0}
	cases := []struct {
		name  string
		input any
	}{
		{"nil", nil},
		{"nil-map", nilMap},
		{"empty-map", Map{}},
		{"nil-list", nilList},
		{"empty-list", []any{}},
		{"mixed", Map{"list": []any{Map{"float": 1.0}, nil, true, "text", 7}, "empty": Map{}}},
		{"nil-and-empty", Map{"nil-map": nilMap, "nil-list": nilList, "empty-list": []any{}, "empty-map": Map{}}},
		{"strings", Map{string([]byte{'k', 0xff}): string([]byte{'v', 0xfe}), "text": "é😀\u007f\u2028\u2029<>&"}},
		{"numbers", []any{int64(-42), uint64(18446744073709551615), json.Number("123456789012345678901234567890"), json.Number("9007199254740993.0"), json.Number("600.0"), json.Number("6e2"), json.Number("1e-1000"), float32(0.1), math.Copysign(0, -1), 1e-5, 1e-4, 1e15, 1e16, 1.2345678901234567}},
		{"defined-map", normalizationMap{"float": 1.0, "nested": []any{json.Number("6e2")}}},
		{"nil-defined-map", normalizationMap(nil)},
		{"typed-map", map[string]int{"number": 7}},
		{"defined-key", map[normalizationKey]any{"number": 1.0}},
		{"defined-list", normalizationList{Map{"float": 1.0}}},
		{"nil-defined-list", normalizationList(nil)},
		{"typed-list", []float32{0.5, 1}},
		{"array", [2]any{Map{"float": 1.0}, []any{nil}}},
		{"bytes", []byte{0, 255}},
		{"nil-bytes", nilBytes},
		{"empty-bytes", []byte{}},
		{"defined-bytes", normalizationBytes{0, 255}},
		{"raw-message", json.RawMessage(`{"n":1.0}`)},
		{"nil-pointer", nilPointer},
		{"pointer", &pointerMap},
		{"struct", struct {
			Number   float64 `json:"number"`
			Hidden   string  `json:"-"`
			Optional string  `json:"optional,omitempty"`
		}{Number: 1.0, Hidden: "hidden"}},
		{"marshaled-map", marshaledMap},
		{"marshaled-list", marshaledList},
		{"pointer-marshaled-map", &marshaledMap},
		{"pointer-marshaled-list", &marshaledList},
		{"marshaled-struct", normalizationMarshaledStruct{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, wrapped := range []struct {
				name  string
				input any
			}{
				{"root", tc.input},
				{"map", Map{"value": tc.input}},
				{"list", []any{tc.input}},
				{"nested", Map{"list": []any{Map{"value": tc.input}}}},
			} {
				t.Run(wrapped.name, func(t *testing.T) {
					want, wantErr := referenceNormalizeNumbers(wrapped.input)
					got, gotErr := normalizeNumbers(wrapped.input)
					if wantErr != nil || gotErr != nil || !reflect.DeepEqual(got, want) {
						t.Fatalf("normalized = %#v, %v; reference = %#v, %v", got, gotErr, want, wantErr)
					}
					wantBytes, wantErr := referenceCanonical(wrapped.input)
					gotBytes, gotErr := Canonical(wrapped.input)
					if wantErr != nil || gotErr != nil || !bytes.Equal(gotBytes, wantBytes) {
						t.Fatalf("canonical = %q, %v; reference = %q, %v", gotBytes, gotErr, wantBytes, wantErr)
					}
					wantClone, err := Decode(wantBytes)
					if err != nil {
						t.Fatal(err)
					}
					if gotClone := Clone(wrapped.input); !reflect.DeepEqual(gotClone, wantClone) {
						t.Fatalf("clone = %#v; reference = %#v", gotClone, wantClone)
					}
				})
			}
		})
	}
}

func TestNormalizeContainersCanonicalGoldens(t *testing.T) {
	t.Parallel()
	var nilMap Map
	var nilList []any
	customMap := normalizationMarshaledMap{"number": 1.0}
	for _, tc := range []struct {
		name  string
		input any
		want  string
	}{
		{"nil-map", nilMap, `{}`},
		{"empty-map", Map{}, `{}`},
		{"nil-list", nilList, `null`},
		{"empty-list", []any{}, `[]`},
		{"nested-nil-empty", Map{"map": nilMap, "list": nilList, "empty": []any{}}, `{"empty":[],"list":null,"map":{}}`},
		{"numbers", []any{7, 7.0, json.Number("7.0"), json.Number("7e0"), json.Number("123456789012345678901234567890"), math.Copysign(0, -1), 1e-5, 1e-4, 1e15, 1e16}, `[7,7.0,7.0,7.0,123456789012345678901234567890,-0.0,1e-05,0.0001,1000000000000000.0,1e+16]`},
		{"invalid-utf8", Map{string([]byte{'k', 0xff}): string([]byte{'v', 0xfe})}, `{"k\ufffd":"v\ufffd"}`},
		{"unicode", []any{"é😀\u007f\u2028\u2029<>&"}, `["\u00e9\ud83d\ude00\u007f\u2028\u2029<>&"]`},
		{"bytes", []byte{0, 255}, `"AP8="`},
		{"nil-bytes", []byte(nil), `null`},
		{"empty-bytes", []byte{}, `""`},
		{"defined-bytes", normalizationBytes{0, 255}, `[0,255]`},
		{"map-marshaler-fallback", customMap, `{"number":1.0}`},
		{"pointer-marshaler-fallback", &customMap, `"map-marshaler"`},
		{"struct-fallback", struct {
			Number float64 `json:"number"`
		}{1.0}, `{"number":1}`},
		{"custom-struct", normalizationMarshaledStruct{}, `{"custom":1.0,"text":"\u00e9"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Canonical(tc.input)
			if err != nil || string(got) != tc.want {
				t.Fatalf("canonical = %q, %v; want %s", got, err, tc.want)
			}
		})
	}
}

func TestNormalizeContainersRefusalsMatchReference(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		input any
	}{
		{"nan", math.NaN()},
		{"positive-infinity", math.Inf(1)},
		{"negative-infinity", float32(math.Inf(-1))},
		{"overflow", json.Number("1e400")},
		{"invalid-number", json.Number("invalid")},
		{"invalid-decimal", json.Number("1.2.3")},
		{"non-string-key", map[int]any{1: "value"}},
		{"channel", make(chan int)},
		{"function", func() {}},
		{"marshal-error", normalizationMarshaledStruct{Fail: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, input := range []any{tc.input, Map{"value": tc.input}, []any{tc.input}, Map{"list": []any{Map{"value": tc.input}}}} {
				_, wantErr := referenceCanonical(input)
				_, gotErr := Canonical(input)
				if wantErr == nil || gotErr == nil || gotErr.Error() != wantErr.Error() {
					t.Fatalf("canonical error = %v; reference = %v", gotErr, wantErr)
				}
				func() {
					defer func() {
						recovered := recover()
						if err, ok := recovered.(error); !ok || err.Error() != wantErr.Error() {
							t.Errorf("Clone panic = %v; want %v", recovered, wantErr)
						}
					}()
					Clone(input)
				}()
			}
		})
	}
}

func TestNormalizeContainersDoNotMutateInputs(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure-%t", fail), func(t *testing.T) {
			child := Map{"number": 1.0, "bytes": []byte{0, 255}}
			list := []any{child, json.Number("6e2")}
			input := Map{"list": list}
			if fail {
				input["bad"] = math.Inf(1)
			}
			_, err := Canonical(input)
			if (err != nil) != fail {
				t.Fatalf("Canonical error = %v", err)
			}
			if child["number"] != 1.0 || list[1] != json.Number("6e2") || !bytes.Equal(child["bytes"].([]byte), []byte{0, 255}) {
				t.Fatal("Canonical mutated an input")
			}
			if fail {
				return
			}
			for _, op := range []struct {
				name string
				run  func(any) any
			}{
				{"normalize", func(v any) any {
					n, err := normalizeNumbers(v)
					if err != nil {
						t.Fatal(err)
					}
					return n
				}},
				{"clone", Clone},
			} {
				t.Run(op.name, func(t *testing.T) {
					result := Obj(op.run(input))
					resultList := List(result["list"])
					Obj(resultList[0])["number"] = "changed"
					resultList[1] = "changed"
					result["added"] = true
					if child["number"] != 1.0 || list[1] != json.Number("6e2") || input["added"] != nil {
						t.Fatal("result aliases input containers")
					}
				})
			}
		})
	}
}

func TestNormalizeContainersMergeOwnershipAndNumbers(t *testing.T) {
	t.Parallel()
	base := Map{"unknown": Map{"number": json.Number("123456789012345678901234567890")}, "nested": Map{"keep": 1.0, "change": 2}, "list": []any{Map{"old": true}}}
	layer := Map{"nested": Map{"change": json.Number("6e2")}, "list": []any{Map{"new": true}}}
	baseBefore, err := referenceCanonical(base)
	if err != nil {
		t.Fatal(err)
	}
	layerBefore, err := referenceCanonical(layer)
	if err != nil {
		t.Fatal(err)
	}
	result := Merge(base, layer)
	got, err := Canonical(result)
	want := `{"list":[{"new":true}],"nested":{"change":600.0,"keep":1.0},"unknown":{"number":123456789012345678901234567890}}`
	if err != nil || string(got) != want {
		t.Fatalf("merge = %s, %v; want %s", got, err, want)
	}
	Obj(result["nested"])["keep"] = "changed"
	Obj(result["unknown"])["number"] = "changed"
	Obj(List(result["list"])[0])["new"] = false
	List(result["list"])[0] = nil
	for _, pair := range []struct {
		input  any
		before []byte
	}{{base, baseBefore}, {layer, layerBefore}} {
		after, err := referenceCanonical(pair.input)
		if err != nil || !bytes.Equal(after, pair.before) {
			t.Fatalf("Merge mutated input: %s, %v", after, err)
		}
	}
}

// These reference functions freeze the pre-fast-path implementation at fe8edcd.
// Recursion and encoding stay independent of the production container paths.
func referenceCanonical(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	normalized, err := referenceNormalizeNumbers(v)
	if err != nil {
		return nil, err
	}
	if err := e.Encode(normalized); err != nil {
		return nil, err
	}
	raw := bytes.TrimSuffix(b.Bytes(), []byte{'\n'})
	firstEscape := bytes.IndexFunc(raw, func(r rune) bool { return r >= 127 })
	if firstEscape < 0 {
		return raw, nil
	}
	var out strings.Builder
	out.Grow(len(raw))
	out.Write(raw[:firstEscape])
	for _, r := range string(raw[firstEscape:]) {
		switch {
		case r == '\u2028':
			out.WriteString(`\u2028`)
		case r == '\u2029':
			out.WriteString(`\u2029`)
		case r >= 127:
			if r <= 0xffff {
				fmt.Fprintf(&out, `\u%04x`, r)
			} else {
				a, z := utf16.EncodeRune(r)
				fmt.Fprintf(&out, `\u%04x\u%04x`, a, z)
			}
		default:
			out.WriteRune(r)
		}
	}
	return []byte(out.String()), nil
}

func referenceNormalizeNumbers(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if n, ok := v.(json.Number); ok {
		if strings.ContainsAny(string(n), ".eE") {
			f, e := strconv.ParseFloat(string(n), 64)
			if e != nil {
				return nil, e
			}
			return referencePythonFloat(f)
		}
		return n, nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Float32, reflect.Float64:
		return referencePythonFloat(rv.Float())
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return nil, errors.New("JSON keys must be strings")
		}
		r := Map{}
		it := rv.MapRange()
		for it.Next() {
			n, e := referenceNormalizeNumbers(it.Value().Interface())
			if e != nil {
				return nil, e
			}
			r[it.Key().String()] = n
		}
		return r, nil
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return nil, nil
		}
		if _, ok := v.([]byte); ok {
			return v, nil
		}
		r := make([]any, rv.Len())
		for i := range r {
			n, e := referenceNormalizeNumbers(rv.Index(i).Interface())
			if e != nil {
				return nil, e
			}
			r[i] = n
		}
		return r, nil
	}
	return v, nil
}
func referencePythonFloat(f float64) (any, error) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return nil, errors.New("non-finite JSON number")
	}
	a := math.Abs(f)
	var s string
	if a != 0 && (a < 1e-4 || a >= 1e16) {
		s = strconv.FormatFloat(f, 'e', -1, 64)
	} else {
		s = strconv.FormatFloat(f, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			s += ".0"
		}
	}
	return json.Number(s), nil
}
