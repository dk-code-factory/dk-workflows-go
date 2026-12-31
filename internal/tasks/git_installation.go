package tasks

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
)

// Git network commands run with a repository-specific environment. Never
// export the installation token to local Git plumbing, validation or models.
func installationGit(ctx context.Context, destination *[]string, dir, remote string, write bool) error {
	gate, bound := servicepolicy.Bound(ctx)
	if !bound {
		return nil
	}
	if gate.Installation() == nil {
		return errors.New("service Git operation requires a GitHub App")
	}
	// Local remotes are passed as explicit HTTPS URLs. Refuse alternate
	// transports, credential helpers and URL rewrites in checkout settings.
	inspect := exec.CommandContext(ctx, "git", "-C", dir, "config", "--local", "--includes", "--null", "--name-only", "--list")
	inspect.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	raw, err := inspect.Output()
	if err != nil {
		return errors.New("cannot verify Git transport settings")
	}
	for _, name := range strings.Split(strings.ToLower(string(raw)), "\x00") {
		switch {
		case strings.HasPrefix(name, "url."), strings.HasPrefix(name, "http."), strings.HasPrefix(name, "credential."), strings.HasPrefix(name, "include"), strings.HasPrefix(name, "protocol."), strings.HasPrefix(name, "filter."), strings.HasPrefix(name, "trace2."), strings.HasPrefix(name, "alias."), name == "core.gitproxy", name == "core.sshcommand", name == "core.fsmonitor", name == "core.askpass", name == "extensions.worktreeconfig":
			return errors.New("unsupported service checkout transport configuration")
		}
	}
	env, err := gate.Installation().GitEnvironment(ctx, remote, write)
	if err != nil {
		return err
	}
	*destination = env
	return nil
}

// The controller owns all network command shapes. A new fetch recipe must
// opt in explicitly so it cannot silently inherit interactive credentials.
func installationRead(ctx context.Context, env *[]string, dir string, args []string) error {
	if _, bound := servicepolicy.Bound(ctx); !bound {
		return nil
	}
	for n := 0; n < len(args); n++ {
		switch args[n] {
		case "-c":
			n++
			continue
		case "--no-replace-objects", "--no-optional-locks":
			continue
		case "fetch":
			if len(args)-n != 6 || args[n+1] != "--no-tags" || args[n+2] != "--no-write-fetch-head" || args[n+3] != "--no-recurse-submodules" {
				return errors.New("unregistered service fetch")
			}
			return installationGit(ctx, env, dir, args[n+4], false)
		case "ls-remote":
			if len(args)-n != 4 || args[n+1] != "--heads" {
				return errors.New("unregistered service ref observation")
			}
			return installationGit(ctx, env, dir, args[n+2], false)
		case "push", "pull", "clone":
			return errors.New("service Git requires the approved transport")
		default:
			return nil
		}
	}
	return nil
}
