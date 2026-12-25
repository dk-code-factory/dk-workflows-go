package gitstate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CommitRules is the controller's bounded policy language. Semantic policies
// must resolve to these constraints, or preparation remains explicitly blocked.
type CommitRules struct {
	MaxAddedLines    int      `json:"max_added_lines"`
	MaxFiles         int      `json:"max_files"`
	MaxMessageLine   int      `json:"max_message_line"`
	SubjectPrefix    string   `json:"subject_prefix"`
	RequiredTrailers []string `json:"required_trailers"`
	Grouping         string   `json:"grouping"`
}

func (p CommitRules) Validate() error {
	if p.MaxAddedLines < 0 || p.MaxFiles < 0 || p.MaxMessageLine < 1 || p.MaxMessageLine > 4096 || p.RequiredTrailers == nil || (p.Grouping != "semantic" && p.Grouping != "one-per-path" && p.Grouping != "single") || !utf8.ValidString(p.SubjectPrefix) || strings.ContainsAny(p.SubjectPrefix, "\r\n\x00") {
		return errors.New("unsupported or contradictory commit rules")
	}
	for _, t := range p.RequiredTrailers {
		if !regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`).MatchString(t) {
			return errors.New("invalid required trailer key")
		}
	}
	return nil
}
func commitTrailers(message string) []string {
	// Read canonical final-paragraph keys for deterministic message rules.
	// Series supplies native interpretation and raw paragraph bytes for rewrite proof.
	lines := strings.Split(strings.TrimRight(message, "\n"), "\n")
	start := len(lines)
	for start > 0 {
		line := lines[start-1]
		if regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*: .+$`).MatchString(line) || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			start--
			continue
		}
		break
	}
	if start == 0 || start == len(lines) || lines[start-1] != "" {
		return []string{}
	}
	return lines[start:]
}
func (p CommitRules) Message(message string) error {
	if !value.Text(message) || len(message) > 64<<10 || strings.ContainsRune(message, 0) {
		return errors.New("bounded nonempty message required")
	}
	failures, err := MessageLines(message, "commit", p.MaxMessageLine)
	if err != nil {
		return err
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	subject := strings.SplitN(message, "\n", 2)[0]
	if !strings.HasPrefix(subject, p.SubjectPrefix) {
		return errors.New("commit subject violates configured prefix")
	}
	trailers := commitTrailers(message)
	for _, key := range p.RequiredTrailers {
		found := false
		for _, line := range trailers {
			found = found || strings.HasPrefix(line, key+": ")
		}
		if !found {
			return fmt.Errorf("commit missing configured %s trailer", key)
		}
	}
	return nil
}

// ValidateCommitSeries assesses every reachable commit, including inherited
// commits and merges. It never substitutes final-diff size for per-commit size.
func ValidateCommitSeries(ctx context.Context, directory, base, head string, p CommitRules) (value.Map, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if base == head {
		return value.Map{"base": base, "head": head, "commits": []any{}}, nil
	}
	series, err := Series(ctx, directory, base, head)
	if err != nil {
		return nil, err
	}
	if p.Grouping == "single" && len(value.List(series["commits"])) != 1 {
		return nil, errors.New("whole series violates configured single grouping")
	}
	for _, raw := range value.List(series["commits"]) {
		c := value.Obj(raw)
		if err = p.Message(value.String(c["message"])); err != nil {
			return nil, fmt.Errorf("%s: %w", c["commit"], err)
		}
		parents := []string{}
		for _, v := range value.List(c["parents"]) {
			parents = append(parents, value.String(v))
		}
		if len(parents) == 0 {
			return nil, errors.New("series commit lacks parent")
		}
		for _, parent := range parents {
			changes, e := IntegrationCommitChanges(ctx, directory, parent, value.String(c["commit"]))
			if e != nil {
				return nil, e
			}
			if p.Grouping == "one-per-path" && len(changes) != 1 {
				return nil, errors.New("whole series violates configured per-path grouping")
			}
			if p.MaxFiles > 0 && len(changes) > p.MaxFiles {
				return nil, errors.New("commit exceeds configured file limit")
			}
			if p.MaxAddedLines > 0 {
				n, e := AddedLines(ctx, directory, parent, value.String(c["commit"]))
				if e != nil {
					return nil, e
				}
				if n > p.MaxAddedLines {
					return nil, errors.New("commit exceeds configured added-line limit")
				}
			}
		}
	}
	return series, nil
}

// RewriteMapping names all original commits represented by one resulting commit.
// Splits repeat a source; grouping may combine only identical author and trailer
// identities. Different authors retain separate commits rather than attribution
// being silently converted into the controller's identity.
type RewriteMapping struct {
	Commit  string   `json:"commit"`
	Sources []string `json:"sources"`
}

func VerifyMappedRewrite(original, candidate value.Map, mapping []RewriteMapping) error {
	if original["base"] != candidate["base"] || !value.Text(original["tree"]) || original["tree"] != candidate["tree"] {
		return errors.New("rewrite changed intended final tree or base")
	}
	originals := map[string]value.Map{}
	for _, raw := range value.List(original["commits"]) {
		c := value.Obj(raw)
		originals[value.String(c["commit"])] = c
	}
	results := value.List(candidate["commits"])
	if len(originals) == 0 || len(mapping) != len(results) {
		return errors.New("complete whole-series rewrite mapping required")
	}
	covered := map[string]bool{}
	previous := value.String(candidate["base"])
	for i, raw := range results {
		c := value.Obj(raw)
		m := mapping[i]
		parents := value.List(c["parents"])
		if m.Commit != c["commit"] || len(m.Sources) == 0 || len(parents) != 1 || parents[0] != previous {
			return errors.New("rewrite mapping lost exact linear parent identity")
		}
		previous = m.Commit
		for _, source := range m.Sources {
			o, ok := originals[source]
			if !ok || !value.Equal(o["author"], c["author"]) || !sameSeriesTrailers(o, c) {
				return errors.New("rewrite lost source author/date or exact trailer mapping")
			}
			if len(value.List(o["parents"])) != 1 {
				return errors.New("merge rewrites require original topology and remain unsupported")
			}
			covered[source] = true
		}
	}
	if len(covered) != len(originals) {
		return errors.New("rewrite omitted inherited source commit")
	}
	return nil
}
