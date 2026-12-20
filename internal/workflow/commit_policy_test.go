package workflow

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCommitPolicyRules(t *testing.T) {
	t.Parallel()
	defaults := gitstate.CommitRules{MaxMessageLine: 72, RequiredTrailers: []string{}, Grouping: "semantic"}
	for _, test := range []struct {
		name   string
		policy any
		want   gitstate.CommitRules
		valid  bool
	}{
		{name: "raw-null", policy: nil, want: defaults, valid: true},
		{name: "empty-object", policy: value.Map{"prompt": "{}"}, want: defaults, valid: true},
		{
			name:   "configured-rules",
			policy: value.Map{"prompt": `{"max_added_lines":10,"max_files":2,"max_message_line":80,"subject_prefix":"fix: ","required_trailers":["Signed-off-by"],"grouping":"one-per-path"}`},
			want:   gitstate.CommitRules{MaxAddedLines: 10, MaxFiles: 2, MaxMessageLine: 80, SubjectPrefix: "fix: ", RequiredTrailers: []string{"Signed-off-by"}, Grouping: "one-per-path"},
			valid:  true,
		},
		{name: "prompt-null", policy: value.Map{"prompt": "null"}},
		{name: "prompt-whitespace-null", policy: value.Map{"prompt": " \nnull\t"}},
		{name: "prompt-array", policy: value.Map{"prompt": "[]"}},
		{name: "prompt-number", policy: value.Map{"prompt": "3"}},
		{name: "prompt-boolean", policy: value.Map{"prompt": "true"}},
		{name: "prompt-string", policy: value.Map{"prompt": `"rules"`}},
		{name: "unknown-prose", policy: value.Map{"prompt": "unknown prose policy"}},
		{name: "unknown-field", policy: value.Map{"prompt": `{"unknown":true}`}},
		{name: "trailing-data", policy: value.Map{"prompt": "{} {}"}},
		{name: "invalid-rules", policy: value.Map{"prompt": `{"max_message_line":0}`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rules, err := parseCommitRules(test.policy, 72)
			if (err == nil) != test.valid {
				t.Fatalf("parseCommitRules error = %v, want valid %t", err, test.valid)
			}
			if test.valid && !value.Equal(rules, test.want) {
				t.Fatalf("rules = %#v, want %#v", rules, test.want)
			}
		})
	}
}
