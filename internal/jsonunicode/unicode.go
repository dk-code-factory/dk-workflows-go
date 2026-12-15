// Package jsonunicode rejects lossy Unicode before JSON string decoding.
package jsonunicode

import (
	"encoding/json"
	"errors"
	"strconv"
	"unicode/utf8"
)

// Validate accepts literal replacement characters and valid surrogate pairs,
// but rejects malformed UTF-8 and unpaired UTF-16 escapes before normalization.
func Validate(raw []byte) error {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return errors.New("answer input requires valid UTF-8 JSON without lossy replacement")
	}
	inside := false
	for i := 0; i < len(raw); i++ {
		if raw[i] == '"' {
			inside = !inside
			continue
		}
		if !inside || raw[i] != '\\' {
			continue
		}
		i++ // JSON validity guarantees a complete escape.
		if raw[i] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return errors.New("answer input contains an unpaired UTF-16 surrogate")
		}
		if code < 0xd800 || code > 0xdbff {
			continue
		}
		if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return errors.New("answer input contains an unpaired UTF-16 surrogate")
		}
		low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return errors.New("answer input contains an unpaired UTF-16 surrogate")
		}
		i += 6
	}
	return nil
}
