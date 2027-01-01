package diagnostics

import (
	"errors"
	"io/fs"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Bound conditions keep the original error for direct callers. Reports use
// only the controller's classification and explicitly selected references.
type bound struct {
	cause error
	code  string
	refs  []string
}

func (b *bound) Error() string { return b.cause.Error() }
func (b *bound) Unwrap() error { return b.cause }

func Bind(err error, code string, refs ...string) error {
	if err == nil {
		return nil
	}
	var prior *bound
	if errors.As(err, &prior) {
		code = prior.code
		refs = append(append([]string{}, prior.refs...), refs...)
	}
	return &bound{err, code, unique(refs)}
}

func unique(refs []string) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, ref := range refs {
		if ref != "" && !seen[ref] {
			result = append(result, ref)
			seen[ref] = true
		}
	}
	return result
}

func references(args []string) []string {
	refs := []string{}
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		flag, v, inline := strings.Cut(args[i], "=")
		switch flag {
		case "--evidence", "--descriptor", "--payload", "--task-key", "--file", "--spec", "--definition", "--report", "--original", "--native-evidence", "--available", "--capabilities", "--native-reviews", "--source", "--operation", "--options", "--workflow", "--state", "--record", "--run-record", "--title-file", "--body-file", "--gate-arguments", "--input", "--key", "--claim", "--run", "--request-id":
		default:
			continue
		}
		if !inline {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				continue
			}
			i++
			v = args[i]
		}
		if v == "" || strings.ContainsAny(v, "\r\n{}[]") || strings.Contains(v, "://") {
			continue
		}
		switch flag {
		case "--task-key", "--key", "--claim", "--run", "--request-id":
			v = flag[2:] + ":" + v
		}
		refs = append(refs, v)
	}
	return unique(refs)
}

// Preparation is only valid at a boundary that cannot have dispatched.
func Preparation(err error, args []string) value.Map {
	// Preparation may encounter an earlier pending operation.
	if result := operationDiagnostic(err, references(args)); result != nil {
		return result
	}
	var path *fs.PathError
	code := "preparation_invalid"
	if errors.As(err, &path) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		code = "evidence_unavailable"
	}
	d := Condition(code, references(args)...)
	d["outcome"] = "error"
	return value.Map{"status": "error", "diagnostic": d}
}

func CLI(err error, args []string) value.Map {
	return Failure(err, references(args)...)
}
