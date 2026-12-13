package experiment

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func sourceFixture(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	if e := os.WriteFile(filepath.Join(root, "source.py"), []byte(content), 0600); e != nil {
		t.Fatal(e)
	}
	return root
}

func TestSelectiveSearchPreservesAllMatchContext(t *testing.T) {
	t.Parallel()
	content := "before\nneedle α\nneedle β\nneedle γ\nafter\nother\n"
	root := sourceFixture(t, content)
	args := json.RawMessage(`{"path":"source.py","query":"needle"}`)
	old, e := searchTool(root).Execute(context.Background(), args)
	if e != nil {
		t.Fatal(e)
	}
	got, e := selectiveSearchTool(root).Execute(context.Background(), args)
	if e != nil {
		t.Fatal(e)
	}
	m := value.Obj(got)
	if value.Bool(m["truncated"]) || len(value.List(m["matches"])) != 3 {
		t.Fatalf("bad search: %#v", m)
	}
	returned := searchContext(t, m)
	if len(returned) != 6 {
		t.Fatalf("overlaps not deduplicated: %#v", returned)
	}
	// Verify every legacy context line appears at the identical line number,
	// rather than merely checking a smaller serialized response.
	for _, raw := range value.List(value.Obj(old)["matches"]) {
		legacy := value.Obj(raw)
		start := value.Int(legacy["context_start"]) - 1
		for n, line := range legacy["lines"].([]string) {
			if strings.Split(content, "\n")[start+n] != line {
				t.Fatal("legacy context mismatch")
			}
			if returned[start+n+1] != line {
				t.Fatal("selective context lost a source line")
			}
		}
	}
}

func TestSelectiveSearchPaginationAndZeroContext(t *testing.T) {
	t.Parallel()
	root := sourceFixture(t, strings.Repeat("hit\n", 70))
	tool := selectiveSearchTool(root)
	seen := []int{}
	for _, offset := range []int{0, 30, 60} {
		args, _ := json.Marshal(value.Map{"path": "source.py", "query": "hit", "context": 0, "match_offset": offset})
		out, e := tool.Execute(context.Background(), args)
		if e != nil {
			t.Fatal(e)
		}
		m := value.Obj(out)
		for _, match := range value.List(m["matches"]) {
			seen = append(seen, value.Int(value.Obj(match)["line"]))
		}
		if value.Int(m["total_matches"]) != 70 || value.Bool(m["truncated"]) != (offset < 60) {
			t.Fatalf("bad pagination: %#v", m)
		}
		if offset < 60 && m["next_match_offset"] != offset+30 {
			t.Fatal("missing next cursor")
		}
	}
	if len(seen) != 70 {
		t.Fatal("lost matches")
	}
	for n, line := range seen {
		if line != n+1 {
			t.Fatal("duplicate/missing match")
		}
	}
}

func searchContext(t *testing.T, result value.Map) map[int]string {
	t.Helper()
	returned := map[int]string{}
	for _, raw := range value.List(result["matches"]) {
		m := value.Obj(raw)
		lines, ok := m["lines"].([]string)
		if !ok {
			continue
		}
		for n, text := range lines {
			line := value.Int(m["context_start"]) + n
			if _, exists := returned[line]; exists {
				t.Fatal("duplicate source line returned", line)
			}
			returned[line] = text
		}
	}
	return returned
}

func TestReadRangesExactMergedAndBounded(t *testing.T) {
	t.Parallel()
	root := sourceFixture(t, "one\ntwo\nthree\nfour\nfive\n")
	tool := readRangesTool(root)
	out, e := tool.Execute(context.Background(), json.RawMessage(`{"path":"source.py","ranges":[{"start_line":4,"end_line":5},{"start_line":1,"end_line":2},{"start_line":2,"end_line":4}]}`))
	if e != nil {
		t.Fatal(e)
	}
	regions := value.List(value.Obj(out)["regions"])
	if len(regions) != 1 || !reflect.DeepEqual(value.Obj(regions[0])["lines"], []string{"one", "two", "three", "four", "five"}) {
		t.Fatalf("bad ranges %#v", out)
	}
	for _, args := range []string{
		`{"path":"source.py","ranges":[]}`,
		`{"path":"source.py","ranges":[{"start_line":0,"end_line":2}]}`,
		`{"path":"source.py","ranges":[{"start_line":3,"end_line":2}]}`,
		`{"path":"source.py","ranges":[{"start_line":1,"end_line":20}]}`,
	} {
		if _, e := tool.Execute(context.Background(), json.RawMessage(args)); e == nil {
			t.Fatalf("invalid range admitted: %s", args)
		}
	}
	large := sourceFixture(t, strings.Repeat("line\n", 1001))
	if _, e := readRangesTool(large).Execute(context.Background(), json.RawMessage(`{"path":"source.py","ranges":[{"start_line":1,"end_line":1001}]}`)); e == nil {
		t.Fatal("line budget ignored")
	}
	hugeLine := sourceFixture(t, strings.Repeat("x", 128<<10)+"hit")
	if _, e := selectiveSearchTool(hugeLine).Execute(context.Background(), json.RawMessage(`{"path":"source.py","query":"hit"}`)); e == nil {
		t.Fatal("byte budget ignored")
	}
}

func TestSelectiveToolsConfinementAndCancellation(t *testing.T) {
	t.Parallel()
	root := sourceFixture(t, "hit\n")
	outside := sourceFixture(t, "secret\n")
	if e := os.Symlink(filepath.Join(outside, "source.py"), filepath.Join(root, "link")); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(filepath.Join(root, ".git"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(root, ".git", "config"), []byte("secret"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"../source.py", "link", ".git/config"} {
		for _, tool := range []struct {
			name string
			args value.Map
		}{{"search", value.Map{"path": name, "query": "secret"}}, {"ranges", value.Map{"path": name, "ranges": []any{value.Map{"start_line": 1, "end_line": 1}}}}} {
			raw, _ := json.Marshal(tool.args)
			var e error
			if tool.name == "search" {
				_, e = selectiveSearchTool(root).Execute(context.Background(), raw)
			} else {
				_, e = readRangesTool(root).Execute(context.Background(), raw)
			}
			if e == nil {
				t.Fatal("escaped source boundary", name)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := selectiveSearchTool(root).Execute(ctx, json.RawMessage(`{"path":"source.py","query":"hit"}`)); e != context.Canceled {
		t.Fatal("cancellation ignored", e)
	}
	if _, e := readRangesTool(root).Execute(ctx, json.RawMessage(`{"path":"source.py","ranges":[{"start_line":1,"end_line":1}]}`)); e != context.Canceled {
		t.Fatal("cancellation ignored", e)
	}
}

type toolProfileBackend struct {
	fakeBackend
	instructions, prompts []string
	toolNames             []string
}

func (b *toolProfileBackend) Run(ctx context.Context, r agents.Request, emit func(agents.Event)) (agents.Response, error) {
	b.instructions = append(b.instructions, r.Agent.Instructions)
	// Terminal receipt IDs differ for every accepted message. They are audit
	// references in previous outcomes, not semantic reviewer instructions.
	payload, e := value.Object([]byte(r.Prompt))
	if e != nil {
		return agents.Response{}, e
	}
	for _, prior := range value.List(value.Obj(payload["inputs"])["previous"]) {
		value.Obj(prior)["evidence"] = "<terminal-receipt>"
	}
	normalized, e := value.Canonical(payload)
	if e != nil {
		return agents.Response{}, e
	}
	b.prompts = append(b.prompts, string(normalized))
	for _, tool := range r.Agent.Tools {
		b.toolNames = append(b.toolNames, tool.Name)
	}
	return b.fakeBackend.Run(ctx, r, emit)
}

func TestSelectiveExperimentPreservesReviewerAssignments(t *testing.T) {
	t.Parallel()
	root := fixture(t, false)
	baseline, candidate := &toolProfileBackend{}, &toolProfileBackend{}
	for _, c := range []struct {
		backend   *toolProfileBackend
		selective bool
	}{{baseline, false}, {candidate, true}} {
		out, e := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: "go", Number: 1, Backend: c.backend, SelectiveSource: c.selective, StageTimeout: 15 * time.Second})
		if e != nil || !out.Complete {
			t.Fatal("experiment failed", e)
		}
	}
	if !reflect.DeepEqual(baseline.instructions, candidate.instructions) || !reflect.DeepEqual(baseline.prompts, candidate.prompts) {
		t.Fatal("selective tools changed semantic reviewer assignment")
	}
	hasRanges, hasRead := false, false
	for _, name := range candidate.toolNames {
		hasRanges = hasRanges || name == "read_ranges"
		hasRead = hasRead || name == "read_file"
	}
	if !hasRanges || !hasRead {
		t.Fatal("selective tools removed baseline source access")
	}
}

func searchSchema(t *testing.T, root string) *jsonschema.Schema {
	t.Helper()
	encoded, e := json.Marshal(selectiveSearchTool(root).InputSchema)
	if e != nil {
		t.Fatal(e)
	}
	resource, e := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	if e != nil {
		t.Fatal(e)
	}
	c := jsonschema.NewCompiler()
	if e = c.AddResource("urn:selective-search", resource); e != nil {
		t.Fatal(e)
	}
	schema, e := c.Compile("urn:selective-search")
	if e != nil {
		t.Fatal(e)
	}
	return schema
}

func TestSelectiveSearchAcceptsObservedNativeContextRequests(t *testing.T) {
	t.Parallel()
	root := sourceFixture(t, "needle\n")
	// These three context-14 calls were rejected before handler entry in the
	// original Codex 1309 run. The other contexts reproduce observed requests
	// across Claude and Codex stages, including the largest observed value65.
	cases := []struct {
		path, query string
		context     int
	}{
		{"tests/integration/__init__.py", "def skip_scylla_version_lt", 14},
		{"cassandra/connection.py", "endpoint.resolve(", 14},
		{"cassandra/cluster.py", "def connection_factory", 14},
		{"source.py", "needle", 20}, {"source.py", "needle", 22},
		{"source.py", "needle", 25}, {"source.py", "needle", 50},
		{"source.py", "needle", 65}, {"source.py", "needle", 100},
	}
	schema := searchSchema(t, root)
	for _, c := range cases {
		t.Run(fmt.Sprintf("%s-context%d", c.path, c.context), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			lines := make([]string, 301)
			for n := range lines {
				lines[n] = fmt.Sprintf("line%d", n+1)
			}
			lines[150] = c.query
			path := filepath.Join(root, c.path)
			if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0600); e != nil {
				t.Fatal(e)
			}
			args := value.Map{"path": c.path, "query": c.query, "context": c.context}
			if e := schema.Validate(args); e != nil {
				t.Fatalf("observed native request still rejected before handler: %v", e)
			}
			raw, _ := json.Marshal(args)
			out, e := selectiveSearchTool(root).Execute(context.Background(), raw)
			if e != nil {
				t.Fatal(e)
			}
			returned := searchContext(t, value.Obj(out))
			if len(returned) != 2*c.context+1 {
				t.Fatal("context silently clamped", len(returned), c.context)
			}
			for n := 150 - c.context; n <= 150+c.context; n++ {
				if returned[n+1] != lines[n] {
					t.Fatal("requested source context changed", n+1)
				}
			}
		})
	}
	for _, contextLines := range []int{-1, 101} {
		args := value.Map{"path": "source.py", "query": "needle", "context": contextLines}
		if e := schema.Validate(args); e == nil {
			t.Fatal("schema admitted context outside advertised bounds")
		}
		raw, _ := json.Marshal(args)
		if _, e := selectiveSearchTool(root).Execute(context.Background(), raw); e == nil {
			t.Fatal("handler admitted context outside advertised bounds")
		}
	}
}
