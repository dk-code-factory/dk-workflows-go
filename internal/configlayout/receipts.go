package configlayout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Scopes selects only the settings consumed by the caller. Domain stores,
// CI exceptions and PR policy can be upgraded independently.
func Scopes(repository, pr string, domains ...string) []string {
	if !strings.HasPrefix(repository, "path:") {
		repository = strings.TrimPrefix(strings.ToLower(repository), "remote:")
	}
	scopes := []string{"user"}
	if repository != "" {
		scopes = append(scopes, "repo:"+repository)
	}
	seen := map[string]bool{}
	for _, domain := range domains {
		var scope string
		switch domain {
		case "ci-exceptions":
			if repository != "" {
				scope = "ci:" + repository
			}
		case "pr-partition":
			if pr != "" {
				scope = "pr:" + pr
			}
		case "rules", "drafting", "completion", "commit-policy", "pr-size":
			if repository != "" {
				scope = "domain:" + repository
			}
		}
		if scope != "" && !seen[scope] {
			scopes = append(scopes, scope)
			seen[scope] = true
		}
	}
	return scopes
}

func acquire(ctx context.Context, loc storage.Locations, write bool, target int, scopes []string) (func(), error) {
	if target == Baseline {
		return lockHistory(ctx, loc, write, target, nil)
	}
	var history History
	release, err := lockHistory(ctx, loc, write, target, &history)
	if err != nil {
		return nil, err
	}
	if history.Active != "" {
		release()
		return nil, fmt.Errorf("configuration upgrade pending; reconcile original request %s", history.Active)
	}
	if len(scopes) == 0 {
		scopes = []string{"user"}
	}
	missing, err := history.Missing(ctx, target, scopes)
	if err != nil {
		release()
		return nil, err
	}
	if len(missing) > 0 {
		release()
		return nil, fmt.Errorf("configuration upgrade required for %s; run upgrade-start", strings.Join(missing, ", "))
	}
	return release, nil
}

// Missing checks only the target revision and never caches evidence beyond
// the history lock. A working file alone cannot complete a Go reservation.
func (h History) Missing(ctx context.Context, target int, required []string) ([]string, error) {
	seen := map[string]bool{}
	for id, row := range h.Records {
		if row["status"] != "applied" || !value.Equal(row["layout_revision"], target) {
			continue
		}
		if _, ok := row["go_upgrade"]; ok {
			if err := VerifyUpgrade(row); err != nil {
				return nil, err
			}
			saved, err := PrivateGit(ctx, h.Directory, "show", "HEAD:"+id+".json")
			committed, decodeErr := value.Decode([]byte(saved))
			if err != nil || decodeErr != nil || !value.Equal(committed, row) {
				return nil, fmt.Errorf("retry upgrade-apply to commit completion receipt for %s", id)
			}
		}
		for _, v := range value.List(value.Obj(row["upgrade"])["scopes"]) {
			if !value.Text(v) {
				return nil, errors.New("invalid configuration upgrade scope")
			}
			seen[value.String(v)] = true
		}
	}
	var missing []string
	for _, scope := range required {
		if !seen[scope] {
			missing = append(missing, scope)
		}
	}
	return missing, nil
}

// VerifyUpgrade checks retained Go reservation evidence before use.
func VerifyUpgrade(row value.Map) error {
	body := value.Merge(row, value.Map{})
	delete(body, "go_digest")
	if row["go_digest"] != value.MustDigest(body) {
		return errors.New("damaged configuration upgrade evidence")
	}
	return nil
}

// PrivateGit isolates private configuration history from the caller’s Git environment.
func PrivateGit(ctx context.Context, dir string, args ...string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("missing private history operation")
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "commit.gpgsign=false", "-c", "user.name=dk-workflows configuration", "-c", "user.email=configuration@localhost"}, args...)...)
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "GIT_") {
			cmd.Env = append(cmd.Env, item)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	result, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("private configuration history %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(result)), nil
}
