package value

import (
	"errors"
	"fmt"
	"strings"
)

// StructuredReport decodes the exact representations accepted from native
// workers without changing the immutable original text.
func StructuredReport(text string) (Map, error) {
	s := strings.TrimSpace(text)
	if strings.HasPrefix(s, "```json\n") && strings.HasSuffix(s, "\n```") {
		s = strings.TrimSuffix(strings.TrimPrefix(s, "```json\n"), "\n```")
	}
	report, err := Object([]byte(s))
	if err != nil {
		return nil, fmt.Errorf("worker did not return a structured report: %w", err)
	}
	if _, ok := report["complete"].(bool); !ok {
		return nil, errors.New("worker report lacks explicit completion")
	}
	if _, ok := report["findings"].([]any); !ok {
		return nil, errors.New("worker report lacks findings array")
	}
	if _, ok := report["evidence"].([]any); !ok {
		return nil, errors.New("worker report lacks evidence array")
	}
	return report, nil
}
