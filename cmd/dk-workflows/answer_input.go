package main

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/jsonunicode"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// encoding/json repairs malformed UTF-8 and unpaired UTF-16 escapes. Answers
// must reject that lossy transport before their original statement is hashed.
// Valid literal U+FFFD and paired Unicode escapes remain ordinary user text.
func decodeDecisionAnswer(raw []byte) (policies.Answer, error) {
	var answer policies.Answer
	if err := jsonunicode.Validate(raw); err != nil {
		return answer, err
	}
	object, err := value.Object(raw)
	if err != nil {
		return answer, err
	}
	err = policies.Decode(object, &answer)
	return answer, err
}
