package gitstate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Workspace Git must address the checkout's real repository and index. Reject
// ambient routing/config injection instead of changing the process environment
// or silently giving inspection and mutation different meanings. Legacy Git
// capture callers retain their existing contracts.
// ValidateWorkspaceEnvironment must precede even read-only context discovery
// for a managed request. Legacy capture helpers keep their existing semantics.
func ValidateWorkspaceEnvironment() error { return workspaceEnvironment() }

func workspaceEnvironment() error {
	routing := map[string]bool{
		"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true, "GIT_INDEX_FILE": true,
		"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
		"GIT_NAMESPACE": true, "GIT_REPLACE_REF_BASE": true, "GIT_GRAFT_FILE": true,
		"GIT_SHALLOW_FILE": true, "GIT_QUARANTINE_PATH": true, "GIT_PREFIX": true,
		"GIT_INTERNAL_SUPER_PREFIX": true, "GIT_IMPLICIT_WORK_TREE": true,
		"GIT_CEILING_DIRECTORIES": true, "GIT_DISCOVERY_ACROSS_FILESYSTEM": true,
		"GIT_EXEC_PATH": true, "GIT_ATTR_SOURCE": true,
	}
	blocked := []string{}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if routing[key] || key == "GIT_CONFIG" || strings.HasPrefix(key, "GIT_CONFIG_") {
			blocked = append(blocked, key)
		}
	}
	sort.Strings(blocked)
	if len(blocked) > 0 {
		return fmt.Errorf("managed workspace rejects ambient Git routing override %s", blocked[0])
	}
	return nil
}
func workspaceCommit(ctx context.Context, directory, ref string) (string, error) {
	if !value.Text(ref) || strings.ContainsRune(ref, 0) {
		return "", errors.New("nonempty Git revision required")
	}
	raw, err := workspaceGit(ctx, directory, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(raw))
	if !oid.MatchString(sha) {
		return "", errors.New("Git did not resolve a full object ID")
	}
	return sha, nil
}
