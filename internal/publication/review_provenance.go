package publication

import (
	"errors"
	"regexp"

	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var reviewHostID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// Only host-supplied identifiers belong in the private preparation. Never
// retain an environment snapshot, session contents or authorization headers.
func reviewOrigin(env func(string) string) value.Map {
	origin := value.Map{}
	if env == nil {
		return origin
	}
	for _, key := range []string{"CODEX_THREAD_ID", "CLAUDE_SESSION_ID", "DK_WORKFLOW_RUN_ID"} {
		id := env(key)
		if reviewHostID.MatchString(id) && !strings.HasPrefix(id, "github_pat_") && !(strings.HasPrefix(id, "gh") && len(id) > 3 && id[3] == '_') {
			origin[key] = id
		}
	}
	return origin
}

// Keep the delivery outcome uncertain regardless of transport diagnostics.
func reviewFailure(failure value.Map, err error) {
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) {
		failure["exit_status"] = exit.ExitCode()
	}
	if status := github.NativeHTTPStatus(err); status != 0 {
		failure["http_status"] = status
	}
}
