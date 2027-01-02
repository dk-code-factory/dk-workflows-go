package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
)

// Decoder.DisallowUnknownFields alone accepts repeated keys and mixed-case
// aliases. Refuse a second value for the same audit field at any depth.
func uniqueFields(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var walk func() error
	walk = func() error {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		delim, nested := token.(json.Delim)
		if !nested {
			return nil
		}
		seen := map[string]bool{}
		for dec.More() {
			if delim == '{' {
				name, err := dec.Token()
				if err != nil {
					return err
				}
				key, ok := name.(string)
				// Match encoding/json's case-insensitive struct field lookup,
				// including Unicode aliases such as the long s.
				key = strings.Map(func(r rune) rune {
					for {
						next := unicode.SimpleFold(r)
						if next <= r {
							return next
						}
						r = next
					}
				}, key)
				if !ok || seen[key] {
					return errors.New("ambiguous audit key")
				}
				seen[key] = true
			}
			if err := walk(); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	}
	return walk()
}
