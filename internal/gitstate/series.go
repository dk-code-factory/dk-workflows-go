// Package gitstate captures immutable Git evidence and checks proposal invariants.
package gitstate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var oid = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)

// Capture physical objects: local replacement refs are not transferred with a
// published commit and cannot establish its tree or ancestry.
func physicalGit(ctx context.Context, directory string, args ...string) ([]byte, error) {
	data, err := tasks.Git(ctx, directory, append([]string{"--no-replace-objects"}, args...)...)
	if err != nil && len(args) > 0 {
		err = fmt.Errorf("%s: %w", args[0], err)
	}
	return data, err
}

func Resolve(ctx context.Context, directory, ref, kind string) (string, error) {
	if !value.Text(ref) || strings.ContainsRune(ref, 0) || (kind != "commit" && kind != "tree") {
		return "", errors.New("nonempty Git revision and commit/tree kind required")
	}
	b, err := physicalGit(ctx, directory, "rev-parse", "--verify", "--end-of-options", ref+"^{"+kind+"}")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(b))
	if !oid.MatchString(sha) {
		return "", errors.New("Git did not resolve a full object ID")
	}
	return sha, nil
}

// AddedLines counts the final diff, including rename records and binary files.
// Commit churn and filename quoting cannot change the result.
func AddedLines(ctx context.Context, directory, base, head string) (int, error) {
	b, err := Resolve(ctx, directory, base, "commit")
	if err != nil {
		return 0, err
	}
	h, err := Resolve(ctx, directory, head, "commit")
	if err != nil {
		return 0, err
	}
	raw, err := physicalGit(ctx, directory, "diff", "--no-ext-diff", "--no-textconv", "--no-relative", "--find-renames", "--numstat", "-z", b, h, "--")
	if err != nil {
		return 0, err
	}
	return ParseNumstat(raw)
}
func ParseNumstat(raw []byte) (int, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	if raw[len(raw)-1] != 0 {
		return 0, errors.New("truncated NUL-delimited numstat")
	}
	fields := bytes.Split(raw, []byte{0})
	total := 0
	for i := 0; i < len(fields)-1; i++ {
		parts := bytes.SplitN(fields[i], []byte{'\t'}, 3)
		if len(parts) != 3 {
			return 0, errors.New("malformed numstat record")
		}
		if len(parts[2]) == 0 {
			if i+2 >= len(fields)-1 || len(fields[i+1]) == 0 || len(fields[i+2]) == 0 {
				return 0, errors.New("truncated rename record")
			}
			i += 2
		}
		binary := string(parts[0]) == "-" && string(parts[1]) == "-"
		if binary {
			continue
		}
		added, err := strconv.Atoi(string(parts[0]))
		if err != nil || added < 0 {
			return 0, errors.New("invalid addition count")
		}
		deleted, err := strconv.Atoi(string(parts[1]))
		if err != nil || deleted < 0 {
			return 0, errors.New("invalid deletion count")
		}
		if added > int(^uint(0)>>1)-total {
			return 0, errors.New("addition count overflow")
		}
		total += added
	}
	return total, nil
}

func MessageLines(message, label string, maximum int) ([]string, error) {
	if maximum < 1 {
		return nil, errors.New("positive maximum line length required")
	}
	if !utf8.ValidString(message) {
		return nil, errors.New("commit message must be UTF-8")
	}
	// Python splitlines recognizes these Unicode line separators as well as CR/LF.
	message = strings.ReplaceAll(message, "\r\n", "\n")
	for _, separator := range []string{"\r", "\v", "\f", "\x1c", "\x1d", "\x1e", "\u0085", "\u2028", "\u2029"} {
		message = strings.ReplaceAll(message, separator, "\n")
	}
	lines := strings.Split(message, "\n")
	errors := []string{}
	for n, line := range lines {
		if length := utf8.RuneCountInString(line); length > maximum {
			errors = append(errors, fmt.Sprintf("%s: line %d has %d characters (maximum %d)", label, n+1, length, maximum))
		}
	}
	return errors, nil
}

func Series(ctx context.Context, directory, base, head string) (value.Map, error) {
	shallow, err := physicalGit(ctx, directory, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(shallow)) != "false" {
		return nil, errors.New("complete series requires a non-shallow repository")
	}
	b, err := Resolve(ctx, directory, base, "commit")
	if err != nil {
		return nil, err
	}
	h, err := Resolve(ctx, directory, head, "commit")
	if err != nil {
		return nil, err
	}
	if _, err = physicalGit(ctx, directory, "merge-base", "--is-ancestor", b, h); err != nil {
		return nil, errors.New("series base must be an ancestor of head")
	}
	raw, err := physicalGit(ctx, directory, "rev-list", "--reverse", b+".."+h)
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(raw))
	if len(ids) == 0 {
		return nil, errors.New("series has no commits")
	}
	commits := make([]any, 0, len(ids))
	for _, id := range ids {
		if !oid.MatchString(id) {
			return nil, errors.New("invalid series commit")
		}
		// NUL is not permitted in Git headers. The final field contains the
		// exact message, including its body, trailers and trailing newline.
		data, err := physicalGit(ctx, directory, "show", "--encoding=UTF-8", "--no-notes", "--no-patch", "--format=format:%H%x00%T%x00%P%x00%an%x00%ae%x00%aI%x00%B", id)
		if err != nil {
			return nil, err
		}
		parts := bytes.SplitN(data, []byte{0}, 7)
		if len(parts) != 7 || !utf8.Valid(data) {
			return nil, errors.New("malformed commit evidence")
		}
		trailers, e := tasks.ControllerGit(ctx, directory, "", parts[6], "interpret-trailers", "--only-trailers", "--only-input")
		if e != nil {
			return nil, e
		}
		rawBlock := ""
		if len(trailers) > 0 {
			rawBlock, e = rawSeriesTrailerBlock(ctx, directory, string(parts[6]))
			if e != nil {
				return nil, e
			}
		}

		commits = append(commits, value.Map{"commit": string(parts[0]), "tree": string(parts[1]), "parents": value.Clone(strings.Fields(string(parts[2]))), "author": value.Map{"name": string(parts[3]), "email": string(parts[4]), "date": string(parts[5])}, "message": string(parts[6]), "trailers": string(trailers), "trailer_block": rawBlock})
	}
	tree, err := Resolve(ctx, directory, h, "tree")
	if err != nil {
		return nil, err
	}
	return value.Map{"base": b, "head": h, "tree": tree, "commits": commits, "fingerprint": value.MustDigest(commits)}, nil
}

// VerifyRewrite checks the candidate series before any ref update or push.
// The host must separately authorize rewriting and enforce its exact ref lease.
func VerifyRewrite(original, candidate value.Map) error {
	if original["base"] != candidate["base"] || !value.Text(original["tree"]) || original["tree"] != candidate["tree"] {
		return errors.New("rewrite changed the base or reviewed final tree")
	}
	if len(value.List(original["commits"])) == 0 || len(value.List(candidate["commits"])) == 0 {
		return errors.New("complete original and candidate series required")
	}
	before, after := value.List(original["commits"]), value.List(candidate["commits"])
	if len(before) != len(after) {
		return errors.New("rewrite requires complete one-to-one authorship/trailer mapping")
	}
	mapping := map[string]string{value.String(original["base"]): value.String(candidate["base"])}
	for i, raw := range before {
		a, b := value.Obj(raw), value.Obj(after[i])
		if !oid.MatchString(value.String(a["commit"])) || !oid.MatchString(value.String(b["commit"])) || !value.Equal(a["author"], b["author"]) || !sameSeriesTrailers(a, b) {
			return errors.New("rewrite changed authorship or exact trailer mapping")
		}
		mapping[value.String(a["commit"])] = value.String(b["commit"])
	}
	for i, raw := range before {
		a, b := value.Obj(raw), value.Obj(after[i])
		ap, bp := value.List(a["parents"]), value.List(b["parents"])
		if len(ap) != len(bp) {
			return errors.New("rewrite changed parent topology")
		}
		for j, p := range ap {
			expected := mapping[value.String(p)]
			if expected == "" {
				expected = value.String(p)
			}
			if bp[j] != expected {
				return errors.New("rewrite lost inherited parent mapping")
			}
		}
	}
	return nil
}

func sameSeriesTrailers(a, b value.Map) bool {
	av, exists := a["trailers"]
	if exists {
		return value.Equal(av, b["trailers"]) && value.Equal(a["trailer_block"], b["trailer_block"])
	}
	return value.Equal(commitTrailers(value.String(a["message"])), commitTrailers(value.String(b["message"])))
}

// rawSeriesTrailerBlock keeps original paragraph bytes, including folded
// lines and spacing. Native stripspace identifies Git's ignored comments without
// guessing the configured comment character. A patch divider ends the message
// portion that Git examines for trailers.
func rawSeriesTrailerBlock(ctx context.Context, directory, message string) (string, error) {
	lines := strings.Split(message, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "---") && (len(line) == 3 || strings.IndexByte(" \t\r\v\f", line[3]) >= 0) {
			lines = lines[:i]
			break
		}
	}
	stripped, e := tasks.ControllerGit(ctx, directory, "", []byte(strings.Join(lines, "\n")), "stripspace", "--strip-comments")
	if e != nil {
		return "", e
	}
	normalized := strings.Split(strings.TrimRight(string(stripped), "\n"), "\n")
	start := len(normalized)
	for start > 0 && normalized[start-1] != "" {
		start--
	}
	first, last, cursor := -1, -1, 0
	for n, line := range normalized {
		if line == "" {
			continue
		}
		matched := -1
		for cursor < len(lines) {
			i := cursor
			cursor++
			if strings.TrimRight(lines[i], " \t\r\v\f") == line {
				matched = i
				break
			}
		}
		if matched < 0 {
			return "", errors.New("native trailer paragraph could not be mapped to exact message bytes")
		}
		if n >= start {
			if first < 0 {
				first = matched
			}
			last = matched
		}
	}
	if first < 0 || last < first {
		return "", errors.New("native trailer paragraph missing")
	}
	return strings.Join(lines[first:last+1], "\n"), nil
}

// CheckMessages validates either one draft or a complete ancestor range.
// Use the captured commit IDs for both content and diagnostics if HEAD moves.
func CheckMessages(ctx context.Context, directory, file, base string, maximum int) (int, error) {
	if (file == "") == (base == "") {
		return 0, errors.New("choose exactly one of --file or --base")
	}
	var issues []string
	count := 1
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return 0, err
		}
		issues, err = MessageLines(string(data), file, maximum)
		if err != nil {
			return 0, err
		}
	} else {
		series, err := Series(ctx, directory, base, "HEAD")
		if err != nil {
			return 0, err
		}
		commits := value.List(series["commits"])
		count = len(commits)
		for _, row := range commits {
			commit := value.Obj(row)
			problems, err := MessageLines(value.String(commit["message"]), value.String(commit["commit"])[:12], maximum)
			if err != nil {
				return 0, err
			}
			issues = append(issues, problems...)
		}
	}
	if len(issues) > 0 {
		return count, errors.New(strings.Join(issues, "\n"))
	}
	return count, nil
}
