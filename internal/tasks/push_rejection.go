package tasks

import (
	"encoding/base64"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var (
	porcelainRejection = regexp.MustCompile(`^!\t([^:\s]+):([^\s]+)\t\[(?:remote rejected|rejected)\] \([^\r\n]+\)$`)
	legacyRejection    = regexp.MustCompile(`^\s*! \[(?:remote rejected|rejected)\]\s+(\S+) -> (\S+) \([^\r\n]+\)$`)
)

// StandalonePushRejected requires a complete original command and exactly
// one matching negative ref status across both byte streams. Remote prose
// and subsequent branch state cannot prove non-delivery.
func StandalonePushRejected(receipt value.Map, directory, remote, commit, ref, expected string) bool {
	code := value.Int(receipt["exit_code"])
	if code <= 0 {
		return false
	}
	stdout, ok := controllerPushEvidence(receipt, directory, remote, commit, ref, expected, code)
	if !ok {
		return false
	}
	stderr, err := base64.StdEncoding.Strict().DecodeString(value.String(receipt["stderr_base64"]))
	return err == nil && exactRefRejection(commit, ref, string(stdout), string(stderr))
}

func exactRefRejection(commit, ref string, streams ...string) bool {
	found := false
	for _, stream := range streams {
		// Unicode whitespace may occur inside a valid ref. Only LF separates rows.
		for _, line := range strings.Split(stream, "\n") {
			if strings.HasPrefix(line, "remote:") {
				continue
			}
			trimmed := strings.Trim(line, " \t\r")
			if trimmed == "Everything up-to-date" || trimmed == "Everything up to date" {
				return false
			}
			switch {
			case strings.Contains(line, "\t") && strings.ContainsRune(" !+=*-", rune(line[0])):
				match := porcelainRejection.FindStringSubmatch(line)
				if found || match == nil || match[1] != commit || match[2] != ref {
					return false
				}
			case strings.Contains(line, " -> ") || strings.HasPrefix(trimmed, "!"):
				match := legacyRejection.FindStringSubmatch(line)
				if found || match == nil || match[1] != commit || (match[2] != ref && match[2] != strings.TrimPrefix(ref, "refs/heads/")) {
					return false
				}
			default:
				continue
			}
			found = true
		}
	}
	return found
}
