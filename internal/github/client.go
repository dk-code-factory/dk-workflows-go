// Package github uses structured gh API calls; Go owns pagination and mutations.
package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type API interface {
	Call(context.Context, string, string, value.Map) (any, error)
}
type CLI struct{ Host, Directory string }

func (c CLI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	if retryableRead(method, path, body) {
		return retryRead(ctx, func(call context.Context) (any, error) { return c.call(call, method, path, body, nil) })
	}
	return c.call(ctx, method, path, body, nil)
}

// CallRecorded hands actual native result evidence to its journal owner before
// returning. No response or API error implies that a request was never sent.
func (c CLI) CallRecorded(ctx context.Context, method, path string, body value.Map, retain func(value.Map) error) (any, error) {
	if retain == nil {
		return nil, errors.New("native result retention required")
	}
	return c.call(ctx, method, path, body, retain)
}
func (c CLI) call(ctx context.Context, method, path string, body value.Map, retain func(value.Map) error) (any, error) {
	if c.Host == "" || strings.ContainsAny(c.Host, "/\x00\r\n") || strings.HasPrefix(path, "-") || strings.ContainsAny(path, "\x00\r\n") {
		return nil, errors.New("invalid GitHub host or API path")
	}
	env, bot, err := c.appEnvironment(ctx, method, path)
	if err != nil {
		return nil, err
	}
	if bot != nil {
		if retain != nil {
			return nil, errors.New("App identity is not a native mutation receipt")
		}
		return bot, nil
	}
	args := []string{"api", "--hostname", c.Host, "--method", method, path, "-H", "Accept: application/vnd.github+json"}
	if method == "POST" && strings.HasSuffix(path, "/dispatches") {
		args = append(args, "-H", "X-GitHub-Api-Version: 2026-03-10")
	}
	var input []byte
	var e error
	if body != nil {
		input, e = json.Marshal(body)
		if e != nil {
			return nil, e
		}
		args = append(args, "--input", "-")
	}
	bounded := retain == nil && retryableRead(method, path, body)
	var stop context.CancelFunc
	if bounded {
		ctx, stop = context.WithCancel(ctx)
		defer stop()
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = c.Directory
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(input)
	start := time.Now().UTC().Format(time.RFC3339Nano)
	var output []byte
	var stdout, stderr *nativeAPIOutput
	if bounded {
		stdout = &nativeAPIOutput{limit: 16 << 20, stop: stop}
		stderr = &nativeAPIOutput{limit: nativeAPIDisplayBytes}
		cmd.Stdout, cmd.Stderr = stdout, stderr
		e = cmd.Run()
		if stdout.count > int64(stdout.limit) {
			return nil, errors.New("GitHub JSON exceeds read limit")
		}
		if e != nil {
			return nil, fmt.Errorf("GitHub %s request failed: %w", method, readFailure(e, stderr))
		}
		output = stdout.prefix
	} else if retain == nil {
		stderr = &nativeAPIOutput{limit: nativeAPIDisplayBytes}
		cmd.Stderr = stderr
		output, e = cmd.Output()
		if e != nil {
			if status := httpStatus.Find(stderr.prefix); status != nil {
				e = fmt.Errorf("%s: %w", status, e)
			}
		}
	} else {
		stdout = &nativeAPIOutput{digest: sha256.New(), limit: nativeAPIResponseBytes}
		stderr = &nativeAPIOutput{digest: sha256.New(), limit: nativeAPIDisplayBytes}
		cmd.Stdout, cmd.Stderr = stdout, stderr
		e = cmd.Run()
		output = stdout.prefix
	}
	var result any
	var decodeErr error
	if len(bytes.TrimSpace(output)) != 0 {
		result, decodeErr = value.Decode(output)
	}
	if retain != nil {
		receipt := value.Map{"native_api_version": 1, "executable": "gh", "argv": args, "directory": c.Directory, "request_body_hash": value.Hash(input), "started_at": start, "ended_at": time.Now().UTC().Format(time.RFC3339Nano), "state": "not-started", "result": result}
		if cmd.ProcessState != nil {
			receipt["state"] = "terminal"
			receipt["pid"] = cmd.Process.Pid
			receipt["exit_code"] = cmd.ProcessState.ExitCode()
		}
		for name, stream := range map[string]*nativeAPIOutput{"output": stdout, "stderr": stderr} {
			if err := retainNativeAPIOutput(receipt, name, stream.prefix); err != nil {
				return nil, err
			}
			receipt[name+"_bytes"] = stream.count
			receipt[name+"_sha256"] = hex.EncodeToString(stream.digest.Sum(nil))
			receipt[name+"_truncated"] = stream.count > int64(len(stream.prefix))
		}
		if stdout.count > nativeAPIResponseBytes {
			result = nil
			receipt["result"] = nil
			decodeErr = errors.New("native API result exceeds retained byte bound")
		}
		if e != nil {
			receipt["error"] = e.Error()
		}
		if err := retain(receipt); err != nil {
			return result, errors.Join(e, decodeErr, err)
		}
	}
	if e != nil {
		if retain == nil {
			result = nil
		}
		return result, fmt.Errorf("GitHub %s request failed; check native gh authentication and access: %w", method, e)
	}
	return result, decodeErr
}

type nativeAPIOutput struct {
	prefix []byte
	count  int64
	digest hash.Hash
	limit  int
	// Only prefix-only reads may stop early. Recorded calls and log tails
	// need byte counts and digests for the entire stream.
	stop context.CancelFunc
}

// Initial bodies can expand sixfold in JSON, and API responses include metadata.
// This API-specific raw bound does not change the shared project-output limit.
const nativeAPIResponseBytes = 1 << 20
const nativeAPIDisplayBytes = 64 << 10

func retainNativeAPIOutput(result value.Map, field string, raw []byte) error {
	limit := nativeAPIResponseBytes
	if field == "stderr" {
		limit = nativeAPIDisplayBytes
	} else if field != "output" {
		return errors.New("unknown native API stream")
	}
	if len(raw) > limit {
		return errors.New("native API raw output exceeds bound")
	}
	text := strings.ToValidUTF8(string(raw), "\ufffd")
	shortened := len(text) > nativeAPIDisplayBytes
	if shortened {
		end := nativeAPIDisplayBytes
		for !utf8.ValidString(text[:end]) {
			end--
		}
		text = text[:end]
	}
	result[field] = text
	result[field+"_base64"] = base64.StdEncoding.EncodeToString(raw)
	result[field+"_retained_bytes"] = len(raw)
	result[field+"_retained_sha256"] = value.Hash(raw)
	result[field+"_presentation_replaced"] = !utf8.Valid(raw)
	result[field+"_presentation_truncated"] = shortened
	return nil
}

func (b *nativeAPIOutput) Write(data []byte) (int, error) {
	b.count += int64(len(data))
	if b.digest != nil {
		_, _ = b.digest.Write(data)
	}
	remaining := b.limit - len(b.prefix)
	if remaining > len(data) {
		remaining = len(data)
	}
	if remaining > 0 {
		b.prefix = append(b.prefix, data[:remaining]...)
	}
	if b.stop != nil && b.count > int64(b.limit) {
		b.stop()
	}
	return len(data), nil
}

type Pull struct {
	HeadRepositoryID                                                                          int `json:"head_repository_id,omitempty"`
	BaseRepositoryID                                                                          int `json:"base_repository_id,omitempty"`
	Host, Repository, URL, Title, Body, Head, Base, BaseTip, HeadRef, BaseRef, HeadRepository string
	Number, AuthorID                                                                          int
	State                                                                                     string
	Draft                                                                                     bool
	Merged                                                                                    bool
	lifecycleComplete                                                                         bool
}

func pullSubject(repository, pr string) (Pull, error) {
	var p Pull
	subject, err := tasks.Identity(repository, pr)
	if err != nil {
		return p, err
	}
	parts := strings.Split(value.String(subject["repository"]), "/")
	u, _ := url.Parse(value.String(subject["pr"]))
	urlParts := strings.Split(u.Path, "/")
	p.Number, _ = strconv.Atoi(urlParts[4])
	p.Host = parts[0]
	p.Repository = parts[1] + "/" + parts[2]
	p.URL = value.String(subject["pr"])
	return p, nil
}

// decodePullMetadata validates one returned subject independently of ancillary
// target-ref availability. Completeness requires the subject and lifecycle
// fields, nonempty revisions, and a nonempty ref when a source repo is present;
// it does not validate Git object/ref syntax or infer deletion from API failure.
func decodePullMetadata(repository, pr string, raw any) (Pull, error) {
	p, err := pullSubject(repository, pr)
	if err != nil {
		return p, err
	}
	m := value.Obj(raw)
	if !value.Equal(m["number"], p.Number) || !strings.EqualFold(value.String(m["html_url"]), p.URL) {
		return p, errors.New("GitHub PR identity disagrees with requested subject")
	}
	p.Title = value.String(m["title"])
	p.Body = value.String(m["body"])
	p.AuthorID = value.Int(value.Obj(m["user"])["id"])
	p.State = value.String(m["state"])
	p.Draft = value.Bool(m["draft"])
	p.Merged = value.Bool(m["merged"])
	head, base := value.Obj(m["head"]), value.Obj(m["base"])
	p.Head = value.String(head["sha"])
	p.Base = value.String(base["sha"])
	p.HeadRef = value.String(head["ref"])
	p.BaseRef = value.String(base["ref"])
	p.HeadRepositoryID = value.Int(value.Obj(head["repo"])["id"])
	p.BaseRepositoryID = value.Int(value.Obj(base["repo"])["id"])
	p.HeadRepository = value.String(value.Obj(head["repo"])["full_name"])
	if !consistentRepositories(value.Obj(head["repo"]), value.Obj(base["repo"])) || !strings.EqualFold(value.String(value.Obj(base["repo"])["full_name"]), p.Repository) || p.Head == "" || p.Base == "" || p.BaseRef == "" || p.AuthorID <= 0 || !value.Equal(value.Obj(m["user"])["id"], p.AuthorID) {
		return p, errors.New("incomplete or conflicting PR repository identity")
	}
	_, draftKnown := m["draft"].(bool)
	_, mergedKnown := m["merged"].(bool)
	_, headRefKnown := head["ref"].(string)
	source, sourcePresent := head["repo"]
	sourceKnown := sourcePresent && source == nil
	if source != nil && p.HeadRepository != "" {
		subject, err := tasks.RepositoryIdentity(p.Host + "/" + p.HeadRepository)
		sourceKnown = err == nil && strings.EqualFold(value.String(subject["repository"]), p.Host+"/"+p.HeadRepository)
	}
	// A null repository is explicit deletion evidence. An empty ref with a
	// present repository is malformed metadata, not proof of branch absence.
	p.lifecycleComplete = draftKnown && mergedKnown && headRefKnown && sourceKnown && (source == nil || p.HeadRef != "") && (p.State == "open" || p.State == "closed")
	return p, nil
}

func enrichPullTarget(ctx context.Context, api API, p Pull) (Pull, error) {
	branch, err := api.Call(ctx, "GET", "repos/"+p.Repository+"/git/ref/heads/"+url.PathEscape(p.BaseRef), nil)
	if err != nil {
		return p, err
	}
	p.BaseTip = value.String(value.Obj(value.Obj(branch)["object"])["sha"])
	if p.BaseTip == "" {
		return p, errors.New("live target branch tip unavailable")
	}
	return p, nil
}

// FetchPull retains metadata-plus-target behavior for general evidence callers.
// Lifecycle controllers use the metadata-first observer before target enrichment.
func FetchPull(ctx context.Context, api API, repository, pr string) (Pull, error) {
	p, err := pullSubject(repository, pr)
	if err != nil {
		return p, err
	}
	raw, err := api.Call(ctx, "GET", fmt.Sprintf("repos/%s/pulls/%d", p.Repository, p.Number), nil)
	if err != nil {
		return p, err
	}
	p, err = decodePullMetadata(repository, pr, raw)
	if err != nil {
		return p, err
	}
	return enrichPullTarget(ctx, api, p)
}
func CurrentAccount(ctx context.Context, api API) (int, error) {
	m, e := api.Call(ctx, "GET", "user", nil)
	if e != nil {
		return 0, e
	}
	id := value.Int(value.Obj(m)["id"])
	if id <= 0 || !value.Equal(value.Obj(m)["id"], id) {
		return 0, errors.New("numeric current GitHub account identity unavailable")
	}
	return id, nil
}
func Pages(ctx context.Context, api API, path, field string) ([]any, error) {
	all := []any{}
	expected := -1
	for page := 1; page <= 10000; page++ {
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		raw, e := api.Call(ctx, "GET", fmt.Sprintf("%s%sper_page=100&page=%d", path, separator, page), nil)
		if e != nil {
			return nil, e
		}
		var list []any
		if field == "" {
			var ok bool
			list, ok = raw.([]any)
			if !ok {
				return nil, errors.New("paginated response must be a list")
			}
		} else {
			m := value.Obj(raw)
			var ok bool
			list, ok = m[field].([]any)
			if !ok {
				return nil, errors.New("missing paginated response field")
			}
			if count, ok := m["total_count"]; ok {
				n := value.Int(count)
				if expected >= 0 && n != expected {
					return nil, errors.New("GitHub listing changed during pagination")
				}
				expected = n
			}
		}
		all = append(all, list...)
		if len(list) < 100 {
			if expected >= 0 && len(all) != expected {
				return nil, errors.New("incomplete GitHub listing")
			}
			return all, nil
		}
	}
	return nil, errors.New("GitHub listing exceeds supported pagination bound")
}
func Conversation(ctx context.Context, api API, p Pull) (value.Map, error) {
	base := "repos/" + p.Repository
	comments, e := Pages(ctx, api, fmt.Sprintf("%s/issues/%d/comments", base, p.Number), "")
	if e != nil {
		return nil, e
	}
	reviews, e := Pages(ctx, api, fmt.Sprintf("%s/pulls/%d/reviews", base, p.Number), "")
	if e != nil {
		return nil, e
	}
	inline, e := Pages(ctx, api, fmt.Sprintf("%s/pulls/%d/comments", base, p.Number), "")
	if e != nil {
		return nil, e
	}
	return value.Map{"comments": comments, "reviews": reviews, "inline_comments": inline}, nil
}
