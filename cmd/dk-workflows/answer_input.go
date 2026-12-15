package main

import (
	"encoding/json"
	"errors"
	"strconv"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// encoding/json repairs malformed UTF-8 and unpaired UTF-16 escapes. Answers
// must reject that lossy transport before their original statement is hashed.
// Valid literal U+FFFD and paired Unicode escapes remain ordinary user text.
func decodeDecisionAnswer(raw []byte) (policies.Answer, error) {
	var answer policies.Answer
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return answer, errors.New("answer input requires valid UTF-8 JSON without lossy replacement")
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
			return answer, errors.New("answer input contains an unpaired UTF-16 surrogate")
		}
		if code < 0xd800 || code > 0xdbff {
			continue
		}
		if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return answer, errors.New("answer input contains an unpaired UTF-16 surrogate")
		}
		low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return answer, errors.New("answer input contains an unpaired UTF-16 surrogate")
		}
		i += 6
	}
	object, err := value.Object(raw)
	if err != nil {
		return answer, err
	}
	err = policies.Decode(object, &answer)
	return answer, err
}
