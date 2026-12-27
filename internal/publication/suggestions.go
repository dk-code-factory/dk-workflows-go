package publication

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const commitSuggestionMutation = `mutation($input:CreateCommitOnBranchInput!){createCommitOnBranch(input:$input){commit{oid url}}}`
const maxSuggestionBytes = 8 * 1024 * 1024

// SuggestionPublisher uses the same journal as other publications. Validation
// must enforce the caller's current policy on this exact reviewed payload.
// GitHub atomically compares expectedHeadOid when advancing the PR head branch.
type SuggestionPublisher struct {
	GitHubPublisher
	Web      github.AutomatedComments
	Validate func(context.Context, value.Map) error
}

func suggestionPull(ctx context.Context, api github.API, pr string) (github.Pull, error) {
	root, _, err := endpoint(pr)
	if err != nil {
		return github.Pull{}, err
	}
	u, _ := url.Parse(pr)
	pin, err := github.ObserveLifecycle(ctx, api, u.Host+"/"+strings.TrimPrefix(root, "repos/"), pr)
	p := pin.Pull
	if err != nil {
		return p, err
	}
	_, identityErr := github.RemoteIdentity("https://" + p.Host + "/" + p.HeadRepository)
	if p.State != "open" || identityErr != nil || !value.Text(p.HeadRef) || !sha.MatchString(p.Head) || !sha.MatchString(p.BaseTip) {
		return p, errors.New("suggestion requires an open PR with an available head branch")
	}
	return p, nil
}

// InspectSuggestion captures the original comment and the live PR snapshot.
func (p SuggestionPublisher) InspectSuggestion(ctx context.Context, pr string, id int) (value.Map, error) {
	if p.API == nil {
		return nil, errors.New("native GitHub API unavailable")
	}
	pull, err := suggestionPull(ctx, p.API, pr)
	if err != nil {
		return nil, err
	}
	source, err := github.FetchSuggestion(ctx, p.API, pull, id)
	if err != nil {
		return nil, err
	}
	fresh, err := suggestionPull(ctx, p.API, pr)
	if err != nil {
		return nil, err
	}
	if !value.Equal(pull, fresh) {
		return nil, errors.New("PR changed while inspecting suggestion")
	}
	canonicalSource := value.Clone(source)
	return value.Map{"source": canonicalSource, "source_hash": value.MustDigest(canonicalSource), "head": pull.Head, "target": pull.BaseTip, "head_repository": pull.HeadRepository, "head_ref": pull.HeadRef, "base": pull.Base, "base_ref": pull.BaseRef, "draft": pull.Draft}, nil
}

// DismissSuggestion reports the unavailable transport without a remote action.
// Configured web-session dismissals go through Prepare and the journal instead.
func (p SuggestionPublisher) DismissSuggestion(ctx context.Context, pr string, id int, sourceHash, reason string) (value.Map, error) {
	if !value.Text(reason) {
		return nil, errors.New("suggestion dismissal requires a concrete reason")
	}
	snapshot, err := p.InspectSuggestion(ctx, pr, id)
	if err != nil {
		return nil, err
	}
	if snapshot["source_hash"] != sourceHash {
		return nil, errors.New("suggestion changed; reassess dismissal")
	}
	return value.Merge(snapshot, value.Map{"status": "web_session_required", "dismissed": false, "reason": reason, "limitation": "GitHub finding dismissal requires an explicitly configured authenticated web session"}), nil
}

func (p SuggestionPublisher) Prepare(ctx context.Context, raw value.Map) (value.Map, value.Map, error) {
	if raw["kind"] == "dismiss-suggestion" {
		return p.prepareDismissal(ctx, raw)
	}
	if raw == nil {
		return nil, nil, errors.New("reviewed suggestion request required")
	}
	request := value.Clone(raw).(value.Map)
	if request["kind"] != "commit-suggestion" || !sha.MatchString(value.String(request["head"])) || !positive(request["comment_id"]) || !value.Text(request["reason"]) || !value.Text(request["message"]) {
		return nil, nil, errors.New("suggestion commit requires head, original comment ID, assessment reason and commit message")
	}
	if err := p.authorize(ctx, request); err != nil {
		return nil, nil, err
	}
	if err := p.validate(ctx, request); err != nil {
		return nil, nil, err
	}
	snapshot, err := p.InspectSuggestion(ctx, value.String(request["pr"]), value.Int(request["comment_id"]))
	if err != nil {
		return nil, nil, err
	}
	if snapshot["head"] != request["head"] || snapshot["source_hash"] != request["source_hash"] {
		return nil, nil, errors.New("PR or suggestion changed; reassess against current code")
	}
	source := value.Obj(value.Clone(snapshot["source"]))
	if request["changes"] == nil {
		pull, err := suggestionPull(ctx, p.API, value.String(request["pr"]))
		if err != nil {
			return nil, nil, err
		}
		s, err := github.FetchSuggestion(ctx, p.API, pull, value.Int(request["comment_id"]))
		if err != nil {
			return nil, nil, err
		}
		if s.Commit != request["head"] || value.MustDigest(value.Clone(s)) != request["source_hash"] {
			return nil, nil, errors.New("stale native suggestion needs explicit reassessed file changes")
		}
		before, err := p.textFile(ctx, pull.HeadRepository, pull.Head, s.Path)
		if err != nil {
			return nil, nil, err
		}
		change, err := NativeSuggestionChange(s, before)
		if err != nil {
			return nil, nil, err
		}
		request["changes"] = []any{change}
	}
	changes := value.List(request["changes"])
	if len(changes) == 0 || len(changes) > 32 {
		return nil, nil, errors.New("one to 32 reviewed existing-file changes required")
	}
	seen, total := map[string]bool{}, 0
	approvedChanges := []any{}
	for _, item := range changes {
		change := value.Obj(item)
		path := value.String(change["path"])
		before, beforeOK := change["before"].(string)
		beforeBlob, blobOK := change["before_blob"].(string)
		after, afterOK := change["after"].(string)
		total += len(before) + len(after)
		if len(change) != 3 || !github.SafeSuggestionPath(path) || seen[path] || beforeOK == blobOK || (blobOK && !sha.MatchString(beforeBlob)) || !afterOK || !utf8.ValidString(before) || !utf8.ValidString(after) || strings.ContainsRune(before+after, 0) || total > maxSuggestionBytes {
			return nil, nil, errors.New("bounded, distinct UTF-8 before/after file changes required")
		}
		if beforeOK {
			beforeBlob = blobID([]byte(before))
		}
		seen[path] = true
		content, err := p.textFile(ctx, value.String(snapshot["head_repository"]), value.String(request["head"]), path)
		if err != nil {
			return nil, nil, err
		}
		if blobID([]byte(content)) != beforeBlob || content == after || !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
			return nil, nil, errors.New("suggested file context changed; reassess before committing")
		}
		// The pinned Git blob supplies original bytes on resume; retain only its
		// identity alongside the exact replacement needed for publication.
		approvedChanges = append(approvedChanges, value.Map{"path": path, "before_blob": beforeBlob, "after": after})
	}
	request["changes"] = approvedChanges
	if !seen[value.String(source["path"])] {
		return nil, nil, errors.New("reviewed changes must include the suggestion's file")
	}
	// Link the outcome without changing supplied attribution or other trailers.
	message := value.String(request["message"])
	if strings.ContainsRune(message, 0) || !utf8.ValidString(message) || strings.Contains(message, "\r") || strings.TrimSpace(strings.SplitN(message, "\n", 2)[0]) == "" {
		return nil, nil, errors.New("UTF-8 commit headline and LF message required")
	}
	if at := strings.IndexByte(message, '\n'); at >= 0 && (at+1 == len(message) || message[at+1] != '\n') {
		return nil, nil, errors.New("commit headline and body require a blank separating line")
	}
	trailer := "Suggestion: " + value.String(source["url"])
	if !strings.Contains(message, trailer) {
		message = strings.TrimRight(message, "\n") + "\n\n" + trailer
	}
	request["message"] = message
	actor, err := p.actor(ctx)
	if err != nil {
		return nil, nil, err
	}
	snapshot["actor"] = projection(actor, "id", "login")
	return snapshot, request, nil
}

func (p SuggestionPublisher) validate(ctx context.Context, request value.Map) error {
	if p.Validate == nil {
		return errors.New("suggestion commit requires a current validation policy resolver")
	}
	return p.Validate(ctx, request)
}

// textFile reads physical tree entries, rejecting symlinks, submodules and
// executable files whose modes cannot be selected by createCommitOnBranch.
func (p SuggestionPublisher) textFile(ctx context.Context, repository, commit, filename string) (string, error) {
	object := commit
	parts := strings.Split(filename, "/")
	for i, part := range parts {
		raw, err := p.API.Call(ctx, "GET", "repos/"+repository+"/git/trees/"+object, nil)
		if err != nil {
			return "", err
		}
		tree := value.Obj(raw)
		if tree["truncated"] != false || value.List(tree["tree"]) == nil {
			return "", errors.New("complete file tree evidence required")
		}
		var entry value.Map
		for _, item := range value.List(tree["tree"]) {
			if value.Obj(item)["path"] == part {
				if entry != nil {
					return "", errors.New("duplicate file tree entry")
				}
				entry = value.Obj(item)
			}
		}
		if entry == nil || !sha.MatchString(value.String(entry["sha"])) {
			return "", errors.New("suggestion file missing at reviewed head")
		}
		if i < len(parts)-1 {
			if entry["type"] != "tree" || entry["mode"] != "040000" {
				return "", errors.New("suggestion path traverses a non-directory")
			}
			object = value.String(entry["sha"])
			continue
		}
		if entry["type"] != "blob" || entry["mode"] != "100644" {
			return "", errors.New("suggestion requires an existing regular non-executable file")
		}
		raw, err = p.API.Call(ctx, "GET", "repos/"+repository+"/git/blobs/"+value.String(entry["sha"]), nil)
		if err != nil {
			return "", err
		}
		blob := value.Obj(raw)
		if blob["encoding"] != "base64" || len(value.String(blob["content"])) > maxSuggestionBytes*2 {
			return "", errors.New("bounded base64 blob evidence required")
		}
		data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(value.String(blob["content"]), "\n", ""))
		if err != nil || len(data) > maxSuggestionBytes || blobID(data) != entry["sha"] {
			return "", errors.New("suggestion blob contents do not match tree")
		}
		return string(data), nil
	}
	return "", errors.New("suggestion file path missing")
}

func blobID(data []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func suggestionRecord(operation value.Map) (value.Map, value.Map, error) {
	record := value.Obj(operation["request"])
	request, expected := value.Obj(record["approved"]), value.Obj(record["expected"])
	if record["kind"] != "commit-suggestion" || request["kind"] != record["kind"] || record["target"] != request["pr"] || expected["head"] != request["head"] || expected["source_hash"] != request["source_hash"] {
		return nil, nil, errors.New("suggestion publication identity changed")
	}
	return request, expected, nil
}

func (p SuggestionPublisher) Check(ctx context.Context, operation value.Map, verified bool) error {
	if value.Obj(operation["request"])["kind"] == "dismiss-suggestion" {
		return p.checkDismissal(ctx, operation, verified)
	}
	request, expected, err := suggestionRecord(operation)
	if err != nil {
		return err
	}
	if err = p.authorize(ctx, request); err != nil {
		return err
	}
	if err = p.validate(ctx, request); err != nil {
		return err
	}
	actor, err := p.actor(ctx)
	if err != nil {
		return err
	}
	if !value.Equal(projection(actor, "id", "login"), expected["actor"]) {
		return errors.New("suggestion commit actor changed")
	}
	if !verified {
		current, approved, err := p.Prepare(ctx, request)
		if err != nil {
			return err
		}
		if !value.Equal(current, expected) || !value.Equal(approved, request) {
			return errors.New("suggestion inputs changed before commit")
		}
		return nil
	}
	pull, err := suggestionPull(ctx, p.API, value.String(request["pr"]))
	if err != nil {
		return err
	}
	if err := p.checkSuggestionSource(ctx, pull, expected); err != nil {
		return err
	}
	if pull.HeadRepository != expected["head_repository"] || pull.HeadRef != expected["head_ref"] || pull.Head != value.Obj(operation["receipt"])["commit"] || pull.BaseTip != expected["target"] || pull.Base != expected["base"] || pull.BaseRef != expected["base_ref"] || pull.Draft != expected["draft"] {
		return errors.New("suggestion commit receipt is historical; PR changed")
	}
	return nil
}

func (p SuggestionPublisher) Send(ctx context.Context, operation value.Map) (any, error) {
	if value.Obj(operation["request"])["kind"] == "dismiss-suggestion" {
		return p.sendDismissal(ctx, operation)
	}
	request, expected, err := suggestionRecord(operation)
	if err != nil {
		return nil, BeforeDispatch(err)
	}
	// Also protect direct adapter callers; the journal rechecks before pending.
	if err = p.Check(ctx, operation, false); err != nil {
		return nil, BeforeDispatch(err)
	}
	additions := []any{}
	for _, item := range value.List(request["changes"]) {
		change := value.Obj(item)
		additions = append(additions, value.Map{"path": change["path"], "contents": base64.StdEncoding.EncodeToString([]byte(value.String(change["after"])))})
	}
	message := strings.SplitN(value.String(request["message"]), "\n\n", 2)
	fields := value.Map{"headline": message[0]}
	if len(message) == 2 {
		fields["body"] = message[1]
	}
	input := value.Map{"branch": value.Map{"repositoryNameWithOwner": expected["head_repository"], "branchName": expected["head_ref"]}, "expectedHeadOid": request["head"], "message": fields, "fileChanges": value.Map{"additions": additions}}
	raw, err := p.API.Call(ctx, "POST", "graphql", value.Map{"query": commitSuggestionMutation, "variables": value.Map{"input": input}})
	if err != nil {
		return nil, err
	}
	m := value.Obj(raw)
	if m["errors"] != nil && !value.Equal(m["errors"], []any{}) {
		return nil, errors.New("GitHub suggestion commit returned GraphQL errors; reconcile without resending")
	}
	commit := value.Obj(value.Obj(value.Obj(m["data"])["createCommitOnBranch"])["commit"])
	if !sha.MatchString(value.String(commit["oid"])) {
		return nil, errors.New("GitHub suggestion commit receipt missing; reconcile without resending")
	}
	return commit, nil
}

// Observe follows at most 100 first-parent commits. A lost response cannot
// trigger another mutation. Every candidate must match parent, actor, message
// and the complete changed-file set and physical blob contents.
func (p SuggestionPublisher) Observe(ctx context.Context, operation value.Map) (any, error) {
	if value.Obj(operation["request"])["kind"] == "dismiss-suggestion" {
		return p.observeDismissal(ctx, operation)
	}
	request, expected, err := suggestionRecord(operation)
	if err != nil {
		return nil, err
	}
	pull, err := suggestionPull(ctx, p.API, value.String(request["pr"]))
	if err != nil {
		return nil, err
	}
	if pull.HeadRepository != expected["head_repository"] || pull.HeadRef != expected["head_ref"] {
		return nil, errors.New("suggestion head branch changed; do not resend")
	}
	commitID := pull.Head
	if operation["status"] == "verified" {
		commitID = value.String(value.Obj(operation["receipt"])["commit"])
	}
	for n := 0; n < 100 && sha.MatchString(commitID) && commitID != request["head"]; n++ {
		raw, err := p.API.Call(ctx, "GET", "repos/"+pull.HeadRepository+"/commits/"+commitID+"?per_page=100", nil)
		if err != nil {
			return nil, err
		}
		commit := value.Obj(raw)
		parents := value.List(commit["parents"])
		if commit["sha"] != commitID || len(parents) == 0 {
			return nil, errors.New("complete suggestion commit ancestry required")
		}
		parent := value.Obj(parents[0])["sha"]
		if parent == request["head"] {
			if len(parents) != 1 || value.Obj(commit["author"])["id"] == nil || !value.Equal(value.Obj(commit["author"])["id"], value.Obj(expected["actor"])["id"]) || value.Obj(commit["commit"])["message"] != request["message"] {
				return nil, errors.New("suggestion commit identity does not match intent; do not resend")
			}
			files := value.List(commit["files"])
			if files == nil || len(files) != len(value.List(request["changes"])) {
				return nil, errors.New("suggestion commit changed-file set differs from intent")
			}
			wanted := map[string]string{}
			for _, item := range value.List(request["changes"]) {
				change := value.Obj(item)
				wanted[value.String(change["path"])] = blobID([]byte(value.String(change["after"])))
			}
			for _, item := range files {
				file := value.Obj(item)
				path := value.String(file["filename"])
				if wanted[path] == "" || file["sha"] != wanted[path] || file["status"] != "modified" {
					return nil, errors.New("suggestion commit files differ from reviewed changes")
				}
				content, err := p.textFile(ctx, pull.HeadRepository, commitID, path)
				if err != nil {
					return nil, err
				}
				if blobID([]byte(content)) != wanted[path] {
					return nil, errors.New("suggestion commit tree differs from reviewed changes")
				}
				delete(wanted, path)
			}
			if len(wanted) != 0 {
				return nil, errors.New("suggestion commit evidence incomplete")
			}
			if response := value.Obj(operation["response"]); response["oid"] != nil && response["oid"] != commitID {
				return nil, errors.New("suggestion commit response disagrees with observed commit")
			}
			return value.Map{"commit": commitID, "source": value.Obj(value.Clone(expected["source"]))["url"], "comment_id": request["comment_id"], "url": "https://" + pull.Host + "/" + pull.HeadRepository + "/commit/" + commitID, "validation": "pending", "head": request["head"]}, nil
		}
		if operation["status"] == "verified" {
			break
		}
		commitID = value.String(parent)
	}
	return nil, errors.New("suggestion commit not observable within ancestry bound; do not resend")
}

// NativeSuggestionChange constructs a reviewed candidate for an ordinary native
// suggestion. Prose suggestions and offsets require caller-supplied before/after.
func NativeSuggestionChange(source github.Suggestion, before string) (value.Map, error) {
	if source.Replacement == nil || source.Side != "RIGHT" || (source.StartSide != "" && source.StartSide != "RIGHT") || source.Line < 1 || source.StartLine < 1 || source.StartLine > source.Line {
		return nil, errors.New("suggestion needs explicit reviewed file changes")
	}
	lines := strings.SplitAfter(before, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if source.Line > len(lines) {
		return nil, errors.New("suggestion line range is outside current file")
	}
	replacement := *source.Replacement
	ending := "\n"
	sample := lines[source.Line-1]
	if !strings.HasSuffix(sample, "\n") && source.Line > 1 {
		sample = lines[source.Line-2]
	}
	if strings.HasSuffix(sample, "\r\n") {
		ending = "\r\n"
		replacement = strings.ReplaceAll(replacement, "\n", ending)
	}
	if replacement != "" && strings.HasSuffix(lines[source.Line-1], "\n") {
		replacement += ending
	}
	after := strings.Join(lines[:source.StartLine-1], "") + replacement + strings.Join(lines[source.Line:], "")
	return value.Map{"path": source.Path, "before": before, "after": after}, nil
}

// SuggestionCommentID accepts the complete numeric comment identity from JSON.
func SuggestionCommentID(v any) (int, error) {
	if !positive(v) {
		return 0, errors.New("positive original suggestion comment ID required")
	}
	return value.Int(v), nil
}

// Readiness consumes the original prose, while allowing GitHub to update diff
// positions after the accepted commit makes the original anchor outdated.
func (p SuggestionPublisher) checkSuggestionSource(ctx context.Context, pull github.Pull, expected value.Map) error {
	original := value.Obj(expected["source"])
	source, err := github.FetchSuggestion(ctx, p.API, pull, value.Int(original["id"]))
	if err != nil {
		return err
	}
	if !value.Equal(projection(value.Obj(value.Clone(source)), "url", "author", "body", "updated_at", "path"), projection(original, "url", "author", "body", "updated_at", "path")) {
		return errors.New("original suggestion changed; receipt remains historical")
	}
	return nil
}
