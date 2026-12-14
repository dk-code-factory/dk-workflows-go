package decisions

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

// PopulateCommitContext evaluates branch integrations against the actual task
// revision. Its effect on applicability participates in the selection hash.
func (s *Store) PopulateCommitContext(ctx context.Context, directory string, q Query) (Query, error) {
	// Prior observations cannot select their own replacements. In particular a
	// previously excluded integration must be reconsidered at a new revision.
	q.CommitContext = nil
	c, err := s.Read(q.Snapshot)
	if err != nil {
		return q, err
	}
	commits := map[string]bool{}
	for _, h := range c.Decisions {
		d := h[len(h)-1]
		if d.MergeCommit != "" {
			commits[d.MergeCommit] = false
		}
	}
	knowledgeIDs, err := selectedKnowledge(c, q)
	if err != nil {
		return q, err
	}
	for _, id := range knowledgeIDs {
		history := c.Knowledge[id]
		var route struct {
			MergeCommit string `json:"merge_commit"`
		}
		if err := json.Unmarshal(history[len(history)-1], &route); err != nil {
			return q, err
		}
		if route.MergeCommit != "" {
			commits[route.MergeCommit] = false
		}
	}
	q.CommitContext = commits
	if len(commits) == 0 {
		return q, nil
	}
	ref := q.Revision
	if ref == "" {
		ref = "HEAD"
	}
	pin, err := tasks.Git(ctx, directory, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return q, err
	}
	history, err := tasks.Git(ctx, directory, "rev-list", strings.TrimSpace(string(pin)))
	if err != nil {
		return q, err
	}
	for _, sha := range strings.Fields(string(history)) {
		if _, ok := commits[sha]; ok {
			commits[sha] = true
		}
	}
	return q, nil
}
