// Package clients compares evidence in enrolled Alternator client trees.
package clients

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const Prefix = "github.com/scylladb/alternator-client-"

type Client struct {
	Language string
	Revision string
	Topic    string
	Note     string
	Line     int
}

func Catalog() []Client {
	return []Client{
		{"golang", "be487f4771173888e77550c458d76b07135bdf94", "routing", "Cluster scope targets all nodes by default.", 71},
		{"java", "b0647f526b769e616be33f84445f5827ea446659", "connections", "The default connection pool allows 400 connections.", 194},
		{"javascript", "f7416b59585a85ecad77f47a323f7ca78ac8f470", "compression", "Browser gzip requests depend on CompressionStream.", 166},
		{"python", "c56b4e79039825c91f5bb6faa8c399d7c558e5c1", "authentication", "Authentication is disabled by default.", 227},
		{"rust", "26365b8dd977085ea20b2427217a24c9cc9520ea", "compatibility", "The client pins its AWS SDK behavior version.", 66},
		{"cpp", "e0c71662d8f1da239d1a5e2b7b37e881131ff64e", "retries", "The retry policy can delegate to the AWS C++ SDK.", 123},
		{"csharp", "f01a790db8782da62c6f234c3e5254eb18bae03d", "balancing", "Node health tracking is enabled by default.", 150},
	}
}
func (c Client) Repository() string { return Prefix + c.Language }

var topics = map[string]string{
	"api":            "dynamodb|getitem|putitem|queryrequest|batchwrite",
	"routing":        "affinity|rout(e|ing)[_ -]?scope|datacenter",
	"discovery":      "localnodes|live[_ -]?nodes|discovery",
	"balancing":      "load[_ -]?balanc|round[_ -]?robin|quarantin|node[_ -]?health",
	"connections":    "connection|keep[_ -]?alive|http[_ -]?client|pool[_ -]?size",
	"retries":        "retr(y|ies)|backoff|failover",
	"errors":         "exception|error|timeout",
	"authentication": "authenticat|sigv4|credentials|no[_ -]?auth",
	"compression":    "gzip|compress|zstd",
	"configuration":  "config|builder|options",
	"compatibility":  "compatib|sdk[_ -]?version|behavior[_ -]?version|runtime[_ -]?matrix",
}

var revision = regexp.MustCompile("^[a-f0-9]{40}$")
var source = regexp.MustCompile(`\.(go|java|py|rs|ts|mjs|js|cpp|hpp|cc|h|cs)$`)
var testFile = regexp.MustCompile(`(^|/)(tests?|integrationtests?|unittests?|specs?)/|(_test|\.test|\.spec|tests?)\.[^.]+$`)

func category(path string) string {
	path = strings.ToLower(path)
	if strings.HasPrefix(path, "scripts/") || strings.HasPrefix(path, ".github/") || strings.HasPrefix(path, "examples/") || strings.Contains(path, "/demo/") {
		return ""
	}
	if path == "readme.md" || strings.HasPrefix(path, "docs/") && strings.HasSuffix(path, ".md") {
		return "docs"
	}
	if !source.MatchString(path) {
		return ""
	}
	if testFile.MatchString(path) {
		return "tests"
	}
	return "source"
}

// Evidence is a navigation aid. Matches confer no test result or authority.
func Inspect(ctx context.Context, client Client, dir string) (value.Map, error) {
	head, err := tasks.Git(ctx, dir, "--no-replace-objects", "rev-parse", "--verify", "HEAD^{commit}")
	rev := strings.TrimSpace(string(head))
	if err != nil || !revision.MatchString(rev) {
		return nil, errors.New("client revision unavailable")
	}
	rows := value.Map{}
	patterns := map[string]*regexp.Regexp{}
	for topic, expr := range topics {
		rows[topic] = value.Map{}
		patterns[topic] = regexp.MustCompile("(?i)" + expr)
	}
	listing, err := tasks.Git(ctx, dir, "--no-replace-objects", "ls-tree", "-rzl", rev)
	if err != nil {
		return nil, err
	}
	remaining := 64 << 20
	files := 0
	for _, raw := range bytes.Split(listing, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		header, path, ok := strings.Cut(string(raw), "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 4 {
			return nil, errors.New("invalid client tree")
		}
		kind := category(path)
		if kind == "" || !strings.HasPrefix(fields[0], "100") {
			continue
		}
		size, err := strconv.Atoi(fields[3])
		files++
		if err != nil || size < 0 || size > remaining || files > 4000 || !revision.MatchString(fields[2]) {
			return nil, errors.New("client inspection limit exceeded")
		}
		remaining -= size
		data, err := tasks.Git(ctx, dir, "--no-replace-objects", "cat-file", "blob", fields[2])
		if err != nil || len(data) != size {
			return nil, errors.New("client blob unavailable")
		}
		if bytes.Contains(data, []byte{0}) {
			continue
		}
		for topic, re := range patterns {
			cell := value.Obj(rows[topic])
			if cell[kind] != nil {
				continue
			}
			match := re.FindIndex(data)
			if match == nil {
				continue
			}
			cell[kind] = value.Map{"path": path, "line": bytes.Count(data[:match[0]], []byte{'\n'}) + 1, "blob": fields[2]}
		}
	}
	if files == 0 {
		return nil, errors.New("no client sources found")
	}
	return value.Map{"revision": rev, "evidence": rows, "files": files}, nil
}

func Compare(observed value.Map) value.Map {
	clients := value.Map{}
	matrix := value.Map{}
	for name := range topics {
		matrix[name] = value.Map{}
	}
	for _, client := range Catalog() {
		repo := client.Repository()
		observation := value.Obj(observed[repo])
		ref := value.Map{"revision": client.Revision, "topic": client.Topic, "note": client.Note, "source": "https://" + repo + "/blob/" + client.Revision + "/README.md#L" + strconv.Itoa(client.Line)}
		status := "unavailable"
		if observation != nil {
			status = "changed"
			if observation["revision"] == client.Revision {
				status = "baseline"
			}
		}
		clients[repo] = value.Map{"status": status, "baseline": ref, "revision": observation["revision"], "files": observation["files"]}
		for topic, raw := range matrix {
			evidence := value.Obj(value.Obj(observation["evidence"])[topic])
			state := "unavailable"
			if evidence != nil {
				state = "unknown"
				if evidence["source"] != nil {
					state = "source_match"
				}
			}
			value.Obj(raw)[repo] = value.Map{"state": state, "evidence": evidence}
		}
	}
	return value.Map{"version": 1, "clients": clients, "topics": matrix, "digest": value.MustDigest([]any{clients, matrix})}
}
