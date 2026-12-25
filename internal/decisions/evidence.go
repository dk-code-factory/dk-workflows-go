package decisions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Evidence is a controller-owned collector. Workers can select a PR or a pinned
// blob interval; they cannot submit fabricated author metadata or API paths.
type Evidence struct {
	Store     *Store
	Directory string
	API       github.API
}

func (e Evidence) Proof(id string, offset int) (value.Map, error) {
	src, data, err := e.readProof(id)
	if err != nil {
		return nil, err
	}
	return proofPage(src, data, offset)
}

// VerificationProof defaults to the exact statement and its captured source
// metadata when repository GitHub evidence has a body. Raw offsets refer to
// the original object, and statement offsets refer to the decoded body.
func (e Evidence) VerificationProof(id string, offset int, raw bool) (value.Map, error) {
	src, data, err := e.readProof(id)
	if err != nil {
		return nil, err
	}
	return e.verificationProof(src, data, offset, raw)
}

// AssignedProof reads immutable evidence for a source pinned by its caller
// from a controller selection. The caller owns the exact source allowlist.
func (e Evidence) AssignedProof(src Source, offset int, raw bool) (value.Map, error) {
	if len(src.SHA256) != 64 || strings.Trim(src.SHA256, "0123456789abcdef") != "" {
		return nil, errors.New("invalid assigned source hash")
	}
	data, err := e.proofBytes(src)
	if err != nil {
		return nil, err
	}
	return e.verificationProof(src, data, offset, raw)
}

func (e Evidence) verificationProof(src Source, data []byte, offset int, raw bool) (value.Map, error) {
	_, repository, _ := strings.Cut(e.Store.Repository, "/")
	if !raw && src.Kind != "code" && strings.HasPrefix(strings.ToLower(src.Endpoint), "repos/"+repository+"/") {
		if body, ok := statementBody(data); ok {
			return statementPage(src, body, offset)
		}
	}
	return proofPage(src, data, offset)
}

func (e Evidence) readProof(id string) (Source, []byte, error) {
	c, err := e.Store.Read("")
	if err != nil {
		return Source{}, nil, err
	}
	src, ok := c.Sources[id]
	if !ok {
		return Source{}, nil, errors.New("unknown proof source")
	}
	b, err := e.proofBytes(src)
	return src, b, err
}

func (e Evidence) proofBytes(src Source) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(e.Store.Root, "proofs", src.SHA256))
	if err != nil {
		return nil, err
	}
	if value.Hash(b) != src.SHA256 {
		return nil, errors.New("damaged proof")
	}
	return b, nil
}

func proofPage(src Source, b []byte, offset int) (value.Map, error) {
	if offset < 0 || offset > len(b) {
		return nil, errors.New("invalid source offset")
	}
	end := offset + 3072
	if end > len(b) {
		end = len(b)
	}
	r := value.Map{"source": src, "encoding": "base64", "data": base64.StdEncoding.EncodeToString(b[offset:end]), "offset": offset, "total_bytes": len(b)}
	if end < len(b) {
		r["next_offset"] = end
	}
	return bounded(r)
}
func (e Evidence) History(ctx context.Context, path string, offset int) (value.Map, error) {
	if !relative(path) || offset < 0 {
		return nil, errors.New("relative history path and nonnegative offset required")
	}
	c, err := e.Store.Read("")
	if err != nil {
		return nil, err
	}
	if c.Coverage.Commit == "" {
		return nil, errors.New("inventory not pinned")
	}
	data, err := tasks.Git(ctx, e.Directory, "log", "--follow", "--format=%H%x00%aI%x00%cI%x00%an <%ae>%x00%B%x00", "--no-decorate", "--no-notes", "--max-count=10", fmt.Sprintf("--skip=%d", offset), c.Coverage.Commit, "--", path)
	if err != nil {
		return nil, err
	}
	// Even one oversized commit message is stored before paging.
	src := Source{ID: "history-" + value.Hash(data)[:24], Kind: "comment", Commit: c.Coverage.Commit, Path: path, Author: "git-history", CheckedAt: now()}
	src, err = e.Store.Capture(ctx, src, data)
	if err != nil {
		return nil, err
	}
	return bounded(value.Map{"source": src.ID, "sha256": src.SHA256, "bytes": len(data), "next_offset": offset + 10, "empty": len(data) == 0, "read_with": "read_decision_proof"})
}
func (e Evidence) CommitPulls(ctx context.Context, sha string) (value.Map, error) {
	if e.API == nil || len(sha) != 40 && len(sha) != 64 || strings.Trim(sha, "0123456789abcdef") != "" {
		return nil, errors.New("exact Git object ID and GitHub API required")
	}
	metadata, err := tasks.Git(ctx, e.Directory, "show", "-s", "--format=%aI%x00%cI%x00%an <%ae>%x00%B", sha)
	if err != nil {
		return nil, err
	}
	fields := strings.SplitN(string(metadata), "\x00", 4)
	if len(fields) != 4 {
		return nil, errors.New("commit provenance unavailable")
	}
	parts := strings.Split(e.Store.Repository, "/")
	rows, err := github.Pages(ctx, e.API, "repos/"+parts[1]+"/"+parts[2]+"/commits/"+sha+"/pulls", "")
	if err != nil {
		return nil, err
	}
	data, err := value.Canonical(value.Map{"commit_metadata": string(metadata), "associated_pulls": rows})
	if err != nil {
		return nil, err
	}
	source := Source{ID: "commit-" + value.Hash(data)[:24], Kind: "comment", Commit: sha, Author: fields[2], CommitAuthorAt: fields[0], CommitterAt: fields[1], CheckedAt: now()}
	source, err = e.Store.Capture(ctx, source, data)
	if err != nil {
		return nil, err
	}
	return bounded(value.Map{"source": source.ID, "sha256": source.SHA256, "bytes": len(data), "read_with": "read_decision_proof"})
}
func (e Evidence) Blob(ctx context.Context, path string, start int) (value.Map, error) {
	if !relative(path) || start < 0 {
		return nil, errors.New("invalid pinned source range")
	}
	c, err := e.Store.Read("")
	if err != nil {
		return nil, err
	}
	if c.Coverage.Commit == "" {
		return nil, errors.New("inventory not pinned")
	}
	data, err := tasks.Git(ctx, e.Directory, "show", c.Coverage.Commit+":"+path)
	if err != nil {
		return nil, err
	}
	if start > len(data) {
		return nil, errors.New("source offset outside blob")
	}
	end := start + 3072
	if end > len(data) {
		end = len(data)
	}
	src := Source{ID: "blob-" + value.MustDigest([]any{c.Coverage.Commit, path, start, end})[:24], Kind: "code", Commit: c.Coverage.Commit, Path: path, Start: start, End: end, Author: "git-blob", CheckedAt: now()}
	src, err = e.Store.Capture(ctx, src, data[start:end])
	if err != nil {
		return nil, err
	}
	r := value.Map{"source": src.ID, "content": string(data[start:end]), "offset": start, "total_bytes": len(data)}
	if end < len(data) {
		r["next_offset"] = end
	}
	return bounded(r)
}
func (e Evidence) Pull(ctx context.Context, number int) (value.Map, error) {
	if e.API == nil || number <= 0 {
		return nil, errors.New("GitHub evidence API and positive PR number required")
	}
	pr := fmt.Sprintf("https://%s/pull/%d", e.Store.Repository, number)
	p, err := github.FetchPull(ctx, e.API, e.Store.Repository, pr)
	if err != nil {
		return nil, err
	}
	conversation, err := github.Conversation(ctx, e.API, p)
	if err != nil {
		return nil, err
	}
	threads, err := github.Threads(ctx, e.API, p)
	if err != nil {
		return nil, err
	}
	// Capture per-source objects, never serialize an unbounded conversation into
	// the model response. PR body creation time never attests sentence dates.
	conversation["threads"] = threads
	// Keep editable PR prose and its actual API timestamps in the captured
	// source. Conversation() deliberately contains only discussion collections.
	rawPull, err := e.API.Call(ctx, "GET", fmt.Sprintf("repos/%s/pulls/%d", p.Repository, number), nil)
	if err != nil {
		return nil, err
	}
	conversation["pull"] = rawPull
	index := []string{}
	collect := func(raw any, endpoint string) error {
		m := value.Obj(raw)
		if m == nil {
			return errors.New("malformed discussion source")
		}
		data, err := value.Canonical(m)
		if err != nil {
			return err
		}
		user := value.Obj(m["user"])
		author := fmt.Sprintf("github:%d", value.Int(user["id"]))
		if author == "github:0" {
			author = "github-login:" + value.String(value.Obj(m["author"])["login"])
		}
		kind := "comment"
		association := value.String(m["author_association"])
		if association == "OWNER" || association == "MEMBER" || contains(e.Store.Policy.Authors, author) {
			kind = "maintainer"
		}
		created, updated := value.String(m["created_at"]), value.String(m["updated_at"])
		if created == "" {
			created = value.String(m["submitted_at"])
		}
		source := Source{ID: "gh-" + value.MustDigest([]any{endpoint, value.Hash(data)})[:24], Kind: kind, URL: value.String(m["html_url"]), CommentID: fmt.Sprint(m["id"]), Endpoint: endpoint, Author: author, CreatedAt: created, UpdatedAt: updated, MergedAt: value.String(m["merged_at"]), CheckedAt: now()}
		source, err = e.Store.Capture(ctx, source, data)
		if err != nil {
			return err
		}
		index = append(index, source.ID)
		return nil
	}
	if err = collect(rawPull, fmt.Sprintf("repos/%s/pulls/%d", p.Repository, number)); err != nil {
		return nil, err
	}
	for _, kind := range []string{"comments", "reviews", "inline_comments"} {
		for _, raw := range value.List(conversation[kind]) {
			m := value.Obj(raw)
			id := value.Int(m["id"])
			if id <= 0 {
				return nil, errors.New("discussion source lacks numeric identity")
			}
			endpoint := fmt.Sprintf("repos/%s/issues/comments/%d", p.Repository, id)
			if kind == "reviews" {
				endpoint = fmt.Sprintf("repos/%s/pulls/%d/reviews/%d", p.Repository, number, id)
			}
			if kind == "inline_comments" {
				endpoint = fmt.Sprintf("repos/%s/pulls/comments/%d", p.Repository, id)
			}
			if err = collect(raw, endpoint); err != nil {
				return nil, err
			}
		}
	}
	threadIndex := []value.Map{}
	for _, raw := range threads {
		m := value.Obj(raw)
		threadIndex = append(threadIndex, value.Map{"id": m["id"], "is_resolved": m["isResolved"], "is_outdated": m["isOutdated"], "path": m["path"]})
	}
	data, err := value.Canonical(value.Map{"source_index": index, "threads": threadIndex, "complete": true, "head": p.Head, "pr": pr})
	if err != nil {
		return nil, err
	}
	src := Source{ID: fmt.Sprintf("pr-%d-%s", number, value.Hash(data)[:16]), Kind: "comment", URL: pr, Author: fmt.Sprintf("github:%d", p.AuthorID), CheckedAt: now()}
	src, err = e.Store.Capture(ctx, src, data)
	if err != nil {
		return nil, err
	}
	return bounded(value.Map{"source": src.ID, "sha256": src.SHA256, "bytes": len(data), "head": p.Head, "state": p.State, "read_with": "read_decision_proof"})
}

// Revalidate checks only directly consumed sources. Missing/deleted evidence
// blocks dependent work instead of advancing a false discussion watermark.
func (e Evidence) Revalidate(ctx context.Context, ids []string) error {
	c, err := e.Store.Read("")
	if err != nil {
		return err
	}
	freshHashes := map[string]string{}
	for _, id := range ids {
		src, ok := c.Sources[id]
		if !ok {
			return errors.New("consumed source missing")
		}
		if src.Stale {
			return fmt.Errorf("consumed source %s is stale", id)
		}
		if src.Kind == "code" {
			if src.Commit == "" {
				return errors.New("consumed code proof is not pinned")
			}
			b, err := tasks.Git(ctx, e.Directory, "cat-file", "blob", src.Commit+":"+src.Path)
			if err != nil {
				return err
			}
			if src.Start < 0 || src.End < src.Start || src.End > len(b) || value.Hash(b[src.Start:src.End]) != src.SHA256 {
				return errors.New("pinned source bytes no longer available")
			}
			continue
		}
		if src.URL == "" && src.Endpoint == "" || src.Kind == "user" {
			continue
		}
		key := "endpoint:" + src.Endpoint
		if src.Endpoint == "" {
			key = "url:" + src.URL
		}
		freshHash, fetched := freshHashes[key]
		if !fetched {
			if e.API == nil {
				return errors.New("consumed live source requires GitHub API revalidation")
			}
			if src.Endpoint != "" {
				parts := strings.Split(e.Store.Repository, "/")
				prefix := "repos/" + parts[1] + "/" + parts[2] + "/"
				if !strings.HasPrefix(src.Endpoint, prefix) || strings.Contains(src.Endpoint, "..") {
					return errors.New("invalid captured source endpoint")
				}
				raw, err := e.API.Call(ctx, "GET", src.Endpoint, nil)
				if err != nil {
					return err
				}
				b, err := value.Canonical(raw)
				if err != nil {
					return err
				}
				freshHash = value.Hash(b)
				if freshHash != src.SHA256 {
					updated := src
					updated.ID = "gh-" + value.MustDigest([]any{src.Endpoint, freshHash})[:24]
					updated.Stale = false
					updated.ReplacedBy = ""
					updated.UpdatedAt = value.String(value.Obj(raw)["updated_at"])
					updated.CheckedAt = now()
					if _, err := e.Store.Capture(ctx, updated, b); err != nil {
						return err
					}
				}
			} else {
				prefix := "https://" + e.Store.Repository + "/pull/"
				if !strings.HasPrefix(src.URL, prefix) {
					return errors.New("live source revalidation unsupported for consumed URL")
				}
				n, err := ParsePositive(strings.TrimPrefix(src.URL, prefix))
				if err != nil {
					return err
				}
				fresh, err := e.Pull(ctx, n)
				if err != nil {
					return err
				}
				freshHash = value.String(fresh["sha256"])
			}
			freshHashes[key] = freshHash
		}
		if freshHash != src.SHA256 {
			_, saveErr := e.Store.Update(ctx, "", func(c *Catalog) error {
				s := c.Sources[id]
				s.Stale = true
				for sid, other := range c.Sources {
					if other.Endpoint != "" && other.Endpoint == s.Endpoint && other.SHA256 == freshHash {
						s.ReplacedBy = sid
					}
				}
				c.Sources[id] = s
				for did, h := range c.Decisions {
					d := h[len(h)-1]
					if d.Status != "retired" && (contains(d.Sources, id) || contains(d.Counterevidence, id)) {
						d.Revision++
						d.Status = "stale"
						c.Decisions[did] = append(h, d)
						c.Coverage.Candidates[did] = "origins"
						c.Coverage.Complete = false
					}
				}
				return nil
			})
			if saveErr != nil {
				return saveErr
			}
			return fmt.Errorf("consumed discussion %s changed; targeted investigation required", id)
		}
	}
	return nil
}

// Maintain scans every closed PR page rather than advancing an unsafe timestamp
// over paginated merge dates. It deliberately retains the discussion gap: the
// API cannot prove detection of deleted comments or all older discussion edits.
func (r *Controller) Maintain(ctx context.Context, api github.API) (Catalog, error) {
	if api == nil {
		return Catalog{}, errors.New("merged-PR catch-up requires native GitHub API")
	}
	unlock, err := storage.Lock(ctx, r.Store.Root+"/.maintenance.lock")
	if err != nil {
		return Catalog{}, err
	}
	defer unlock()
	parts := strings.Split(r.Store.Repository, "/")
	name := parts[1] + "/" + parts[2]
	rows, err := github.Pages(ctx, api, "repos/"+name+"/pulls?state=all&sort=updated&direction=asc", "")
	if err != nil {
		return Catalog{}, err
	}
	c, err := r.Store.Read("")
	if err != nil {
		return c, err
	}
	if c.Maintenance["discussion_coverage_gap"] == "" {
		c, err = r.Store.Update(ctx, "", func(c *Catalog) error {
			c.Maintenance["discussion_coverage_gap"] = "GitHub PR updated_at cannot prove complete old-comment edit/deletion coverage; consumed proofs require live revalidation"
			return nil
		})
		if err != nil {
			return c, err
		}
	}
	ancestors := map[string]bool{}
	baseline := c.Maintenance["baseline_commit"]
	if baseline == "" && c.Coverage.Commit != "" && r.Directory != "" {
		baseline = c.Coverage.Commit
		c, err = r.Store.Update(ctx, "", func(c *Catalog) error { c.Maintenance["baseline_commit"] = baseline; return nil })
		if err != nil {
			return c, err
		}
	}
	if baseline != "" && r.Directory != "" {
		history, err := tasks.Git(ctx, r.Directory, "rev-list", baseline)
		if err != nil {
			return c, err
		}
		for _, sha := range strings.Fields(string(history)) {
			ancestors[sha] = true
		}
	}
	overlays := map[string]bool{}
	for _, h := range c.Decisions {
		d := h[len(h)-1]
		if d.OverlayPR != "" {
			overlays[d.OverlayPR] = true
		}
	}
	skipped := map[string]string{}
	flush := func() error {
		if len(skipped) == 0 {
			return nil
		}
		var e error
		c, e = r.Store.Update(ctx, "", func(c *Catalog) error {
			for key, revision := range skipped {
				c.Maintenance[key] = revision
			}
			c.Maintenance["discussion_coverage_gap"] = "GitHub PR updated_at cannot prove complete old-comment edit/deletion coverage; consumed proofs require live revalidation"
			return nil
		})
		if e == nil {
			skipped = map[string]string{}
		}
		return e
	}
	budget := r.Budget
	if budget <= 0 {
		budget = 100
	}
	for _, raw := range rows {
		row := value.Obj(raw)
		n := value.Int(row["number"])
		if n <= 0 {
			return c, errors.New("malformed PR catch-up record")
		}
		key := fmt.Sprintf("pr-%d", n)
		revision := value.MustDigest(row)
		url := value.String(row["html_url"])
		unmerged := value.String(row["merged_at"]) == ""
		if c.Maintenance[key] == revision && (url != r.PR || !unmerged || c.Maintenance["overlay-"+key] == revision) {
			continue
		}
		// Initial source discovery owns historical origins already integrated in
		// its pinned tree. Catch-up starts after that exact ancestry baseline,
		// rather than paying to re-investigate every historical merged PR.
		if unmerged && r.PR != "" && url != r.PR || unmerged && r.PR == "" && baseline != "" || c.Maintenance[key] == "" && ancestors[value.String(row["merge_commit_sha"])] && !overlays[url] {
			skipped[key] = revision
			continue
		}
		if err = flush(); err != nil {
			return c, err
		}
		if budget <= 0 {
			return c, errors.New("decision catch-up budget exhausted; dependent work remains paused")
		}
		collector := Evidence{r.Store, r.Directory, api}
		proof, e := collector.Pull(ctx, n)
		if e != nil {
			return c, e
		}
		if r.Worker == nil {
			return c, errors.New("decision maintenance investigator unavailable")
		}
		report, e := r.Worker.Investigate(ctx, "maintenance", value.Map{"pr": row["html_url"], "source": proof["source"], "merged_at": row["merged_at"], "instruction": "Inspect this complete paged conversation for non-obvious decisions, scoped revisions and counterevidence. Return candidates and questions. Unmerged candidates must remain PR overlays. Explicit sources are required for revisions; code drift alone cannot change intent."})
		budget--
		if e != nil {
			return c, e
		}
		// Feed discoveries through the same independent origins/verify/reconcile
		// pipeline. No maintainer-looking prose is automatically confirmed.
		c, e = r.Store.Update(ctx, "", func(c *Catalog) error {
			merged := value.String(row["merged_at"]) != ""
			branch := value.String(value.Obj(row["base"])["ref"])
			if merged {
				for id, h := range c.Decisions {
					d := h[len(h)-1]
					if d.Status != "retired" && d.OverlayPR != "" && d.OverlayPR == url {
						d.Scope.Clauses = append([]Clause(nil), d.Scope.Clauses...)
						d.Revision++
						d.OverlayPR = ""
						d.MergeCommit = value.String(row["merge_commit_sha"])
						for j := range d.Scope.Clauses {
							if len(d.Scope.Clauses[j].Branches) == 0 && branch != "" {
								d.Scope.Clauses[j].Branches = []string{branch}
							}
						}
						d.Status = "provisional"
						// A PR index covers mutable conversation metadata. Keep the
						// pre-merge index in history and reverify individual statements.
						current := value.String(proof["source"])
						active := []string{}
						for _, sid := range d.Sources {
							src := c.Sources[sid]
							if sid != current && src.URL == url && src.Endpoint == "" && strings.HasPrefix(sid, key+"-") {
								d.HistoricalSources = append(d.HistoricalSources, sid)
							} else {
								active = append(active, sid)
							}
						}
						if !contains(active, current) {
							active = append(active, current)
						}
						d.Sources = active
						c.Decisions[id] = append(h, d)
						c.Coverage.Candidates[id] = "verify"
						c.Coverage.Complete = false
					}
				}
			}
			if proposed := report["candidates"]; proposed != nil {
				var ds []Decision
				b, _ := value.Canonical(proposed)
				if err := json.Unmarshal(b, &ds); err != nil {
					return err
				}
				for _, d := range ds {
					d.ID = "pr-" + value.MustDigest([]any{n, proof["source"], d.Constraint})[:24]
					d.Revision = 1
					d.Status = "provisional"
					d.DiscoveredAt = now()
					d.VerifiedAt = ""
					d.Verification = ""
					d.Sources = []string{value.String(proof["source"])}
					d.DecisionDate = ""
					d.DateSource = ""
					d.Supersedes = nil
					d.SupersessionSource = ""
					d.OverlayPR = ""
					if row["merged_at"] == nil || value.String(row["merged_at"]) == "" {
						d.OverlayPR = value.String(row["html_url"])
					} else {
						d.MergeCommit = value.String(row["merge_commit_sha"])
						for j := range d.Scope.Clauses {
							if len(d.Scope.Clauses[j].Branches) == 0 && branch != "" {
								d.Scope.Clauses[j].Branches = []string{branch}
							}
						}
					}
					// The legacy ID only includes the constraint. Compare the
					// original proposal so replay preserves subsequent revisions.
					if history := c.Decisions[d.ID]; len(history) > 0 {
						original := history[0]
						original.DiscoveredAt = ""
						proposal := d
						proposal.DiscoveredAt = ""
						if value.Equal(original, proposal) {
							continue
						}
						d.ID = "pr-" + value.MustDigest(proposal)[:24]
						if len(c.Decisions[d.ID]) > 0 {
							continue
						}
					}
					if err := ValidateDecision(d, *c, r.Store.Policy); err != nil {
						return err
					}
					c.Decisions[d.ID] = []Decision{d}
					c.Coverage.Candidates[d.ID] = "origins"
					c.Coverage.Complete = false
				}
			}
			for _, raw := range value.List(report["questions"]) {
				var q Question
				b, _ := json.Marshal(raw)
				if err := json.Unmarshal(b, &q); err != nil {
					return err
				}
				if q.Text == "" {
					return errors.New("empty maintenance question")
				}
				q.ID = "maintenance-" + value.MustDigest([]any{n, proof["source"], q.Text})[:24]
				if q.Kind == "" {
					q.Kind = "contradiction"
				}
				before := len(c.Coverage.Questions)
				retainQuestion(c, "", q.ID, q)
				if len(c.Coverage.Questions) > before {
					c.Coverage.Complete = false
				}
			}
			c.Maintenance[key] = revision
			if unmerged && url == r.PR {
				c.Maintenance["overlay-"+key] = revision
			}
			c.Maintenance["discussion_coverage_gap"] = "GitHub PR updated_at cannot prove complete old-comment edit/deletion coverage; consumed proofs require live revalidation"
			return nil
		})
		if e != nil {
			return c, e
		}
	}
	if err = flush(); err != nil {
		return c, err
	}
	return c, nil
}
