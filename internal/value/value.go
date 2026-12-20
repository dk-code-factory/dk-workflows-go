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
	"math/big"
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
	// Reject numbers outside the canonical representation at the input boundary,
	// before callers use Clone or MustDigest on otherwise valid JSON.
	if err := validateDecodedNumbers(v); err != nil {
		return nil, fmt.Errorf("invalid JSON number: %w", err)
	}
	return v, nil
}

// validateDecodedNumbers checks the values produced by Decoder.UseNumber.
// The decoded containers and original number strings are returned to the caller.
func validateDecodedNumbers(v any) error {
	switch v := v.(type) {
	case json.Number:
		_, err := normalizeNumbers(v)
		return err
	case Map:
		for _, field := range v {
			if err := validateDecodedNumbers(field); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range v {
			if err := validateDecodedNumbers(item); err != nil {
				return err
			}
		}
	}
	return nil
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
		if i, err := strconv.Atoi(string(n)); err == nil {
			return i
		}
		// Integer schemas also accept decimal and exponent notation. Check the
		// magnitude before exact parsing so extreme exponents cannot expand into
		// arbitrarily large integers. Preserve precision near the int limits.
		f, err := n.Float64()
		limit := math.Ldexp(1, strconv.IntSize-1)
		if err != nil || f == 0 || f < -limit || f > limit || math.Trunc(f) != f {
			return 0
		}
		r, ok := new(big.Rat).SetString(string(n))
		if !ok || !r.IsInt() || !r.Num().IsInt64() {
			return 0
		}
		i := r.Num().Int64()
		if int64(int(i)) == i {
			return int(i)
		}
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
	switch v := v.(type) {
	case Map:
		r := make(Map, len(v))
		for k, field := range v {
			n, e := normalizeNumbers(field)
			if e != nil {
				return nil, e
			}
			r[k] = n
		}
		return r, nil
	case []any:
		if v == nil {
			return nil, nil
		}
		r := make([]any, len(v))
		for i, item := range v {
			n, e := normalizeNumbers(item)
			if e != nil {
				return nil, e
			}
			r[i] = n
		}
		return r, nil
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
