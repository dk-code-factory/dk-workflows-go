package config

import (
	"errors"
	"regexp"
)

// DefaultRole describes the responsibility of a known skill. Unknown skills
// need an explicit invocation role or a controller that assigns one (for
// example, every entry in a reviewer list is a reviewer).
func DefaultRole(skill string) string {
	return skillRoles[CanonicalSkill(skill)]
}

var skillRoles = map[string]string{
	DevelopSkill:                                      "development-controller",
	ValidationSkill:                                   "validation-controller",
	RepoDecisions:                                     "repository-decisions",
	"dk-workflows:dk-pr-decisions":                    "repository-decisions",
	"dk-workflows:dk-pr-iter":                         "pr-router",
	"dk-workflows:dk-pr-fix":                          "pr-fix-coordinator",
	"dk-workflows:dk-pr-review":                       "pr-review-coordinator",
	"dk-workflows:dk-pr-reviewers-run":                "review-coordinator",
	"dk-workflows:dk-pr-feedback-address":             "implementation",
	"dk-workflows:dk-plain-english":                   "implementation",
	"dk-workflows:dk-asd-ste100":                      "implementation",
	"dk-workflows:dk-code-simplify":                   "reviewer",
	"dk-workflows:dk-pr-review-alternatives":          "reviewer",
	"dk-workflows:dk-pr-alternatives":                 "reviewer",
	"dk-workflows:dk-issue-alternatives":              "reviewer",
	"dk-workflows:dk-alternatives-review":             "reviewer",
	"dk-workflows:dk-pr-feedback-read":                "feedback-reader",
	"dk-workflows:dk-pr-feedback-reply":               "feedback-replier",
	"dk-workflows:dk-ci":                              "ci-observer",
	"dk-workflows:dk-ci-approve":                      "ci-approver",
	"dk-workflows:dk-ci-flakes":                       "ci-investigator",
	"dk-workflows:dk-config":                          "configuration-agent",
	"dk-workflows:dk-preferences":                     "preferences-agent",
	"dk-workflows:dk-issue":                           "issue-author",
	"dk-workflows:dk-pr-description":                  "pr-description-author",
	"dk-workflows:dk-commit-message":                  "commit-message-author",
	"dk-workflows:dk-commit-split":                    "commit-organizer",
	"dk-workflows:dk-pr-split":                        "pr-organizer",
	"dk-workflows:dk-pr-approvers":                    "reviewer-selector",
	"dk-workflows:dk-repo-onboard":                    "repository-onboarding",
	"dk-workflows:dk-pr-publish":                      "publisher",
	"dk-workflows:dk-pr-review-post":                  "review-publisher",
	"code-review:code-review":                         "reviewer",
	"code-review-ad:code-review-ad":                   "reviewer",
	"code-review-matpocock:code-review-matpocock":     "reviewer",
	"code-review-multifactor:code-review-multifactor": "reviewer",
	"code-review-qodo:code-review-qodo":               "reviewer",
	"review-multiactor:review-multiactor":             "reviewer",
}

var rolePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

func ValidateRole(role string) error {
	if !rolePattern.MatchString(role) || role == "worker" || role == "agent" || role == "default" {
		return errors.New("agent role must describe its responsibility using lowercase letters, digits and hyphens; generic worker, agent and default roles are not supported")
	}
	return nil
}
