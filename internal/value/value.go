// Package value preserves the canonical JSON identities used by dk-workflows.
package value

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf16"
)

type Map = map[string]any

func Decode(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	var trailing any
	if err := d.Decode(&trailing); err != io.EOF {
		return nil, errors.New("multiple or malformed JSON values")
	}
	return v, nil
}
func Object(data []byte) (Map, error) {
	v, err := Decode(data)
	if err != nil {
		return nil, err
	}
	m, ok := v.(Map)
	if !ok {
		return nil, errors.New("JSON object required")
	}
	return m, nil
}
func Canonical(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	normalized, err := normalizeNumbers(v)
	if err != nil {
		return nil, err
	}
	if err := e.Encode(normalized); err != nil {
		return nil, err
	}
	raw := strings.TrimSuffix(b.String(), "\n")
	var out strings.Builder
	for _, r := range raw {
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
func Digest(v any) (string, error) {
	b, e := Canonical(v)
	if e != nil {
		return "", e
	}
	return Hash(b), nil
}
func MustDigest(v any) string {
	s, e := Digest(v)
	if e != nil {
		panic(e)
	}
	return s
}
func Hash(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func Clone(v any) any {
	b, e := Canonical(v)
	if e != nil {
		panic(e)
	}
	r, e := Decode(b)
	if e != nil {
		panic(e)
	}
	return r
}
func Obj(v any) Map       { m, _ := v.(Map); return m }
func List(v any) []any    { m, _ := v.([]any); return m }
func String(v any) string { s, _ := v.(string); return s }
func Bool(v any) bool     { s, _ := v.(bool); return s }
func Int(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := strconv.Atoi(string(n))
		return i
	}
	return 0
}
func Merge(base, layer Map) Map {
	r := Map{}
	for k, v := range base {
		r[k] = Clone(v)
	}
	for k, v := range layer {
		if m, ok := v.(Map); ok && Obj(r[k]) != nil {
			r[k] = Merge(Obj(r[k]), m)
		} else {
			r[k] = Clone(v)
		}
	}
	return r
}
func Equal(a, b any) bool {
	x, e := Canonical(a)
	if e != nil {
		return false
	}
	y, e := Canonical(b)
	return e == nil && bytes.Equal(x, y)
}
func Text(v any) bool {
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0)
}

func normalizeNumbers(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if n, ok := v.(json.Number); ok {
		if strings.ContainsAny(string(n), ".eE") {
			f, e := strconv.ParseFloat(string(n), 64)
			if e != nil {
				return nil, e
			}
			return pythonFloat(f)
		}
		return n, nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Float32, reflect.Float64:
		return pythonFloat(rv.Float())
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return nil, errors.New("JSON keys must be strings")
		}
		r := Map{}
		it := rv.MapRange()
		for it.Next() {
			n, e := normalizeNumbers(it.Value().Interface())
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
			n, e := normalizeNumbers(rv.Index(i).Interface())
			if e != nil {
				return nil, e
			}
			r[i] = n
		}
		return r, nil
	}
	return v, nil
}
func pythonFloat(f float64) (any, error) {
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
