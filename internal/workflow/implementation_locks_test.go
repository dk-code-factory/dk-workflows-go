package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestManagedAndOrdinaryWritersSharePhysicalParentLocks(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"modify", "rename-source", "rename-destination", "new-parent", "file-alias"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			f, root := nestedImplementationFixture(t)
			f.directory, f.sdk.Directory, f.runtime.Directory = root, root, root
			effect := fileEffect{Kind: "modify", Path: "sub/a.go", Expected: value.Hash([]byte("before\n")), ExpectedMode: 0644, Content: "after\n", Mode: 0644}
			ordinaryRoot, ordinaryPath, ordinaryExpected := filepath.Join(root, "sub"), "a.go", effect.Expected
			if kind == "file-alias" {
				if err := os.Symlink("sub/a.go", filepath.Join(root, "logical.go")); err != nil {
					t.Fatal(err)
				}
				effect.Path = "logical.go"
			}
			if kind == "rename-source" || kind == "rename-destination" {
				if err := os.Mkdir(filepath.Join(root, "dest"), 0755); err != nil {
					t.Fatal(err)
				}
				effect = fileEffect{Kind: "rename", Path: "dest/moved.go", PreviousPath: "sub/a.go", Expected: effect.Expected, ExpectedMode: 0644, Mode: 0644}
				if kind == "rename-destination" {
					ordinaryRoot, ordinaryPath, ordinaryExpected = filepath.Join(root, "dest"), "moved.go", ""
				}
			}
			if kind == "new-parent" {
				effect = fileEffect{Kind: "add", Path: "new/deep/a.go", Content: "after\n", Mode: 0644}
				ordinaryRoot, ordinaryPath, ordinaryExpected = filepath.Join(root, "new"), "deep/a.go", ""
			}
			definition := LeafDefinition{Store: f.store, Directory: root, Config: config.Loader{Locations: f.loc}, Execution: func(r Request) (value.Map, error) {
				return f.sdk.ExecutionIdentity(r, "implementation-offline-fixture-v1"), nil
			}}
			f.managed.Spec = definition.Spec
			f.effects = []fileEffect{effect}
			ready, resume := make(chan struct{}), make(chan struct{})
			// For creation, stop after the parent exists but before the new inode's
			// descriptor chmod/application; the preexisting path reservation still wins.
			point := "after-intent"
			if kind == "new-parent" {
				point = "after-parent-opened"
			}
			paused := false
			f.fault = func(at string) error {
				if at == point && !paused {
					paused = true
					close(ready)
					select {
					case <-resume:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			}
			type result struct {
				out Outcome
				err error
			}
			done := make(chan result, 1)
			go func() { out, err := f.executeContext(ctx); done <- result{out, err} }()
			select {
			case <-ready:
			case got := <-done:
				t.Fatal("managed effect did not reach locked boundary", got)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			alias := filepath.Join(t.TempDir(), "physical-alias")
			if err := os.Symlink(ordinaryRoot, alias); err != nil {
				t.Fatal(err)
			}
			ordinary := &Runtime{Locations: f.loc, Directory: alias, Repository: f.runtime.Repository}
			tools, err := ordinary.RepositoryToolsContext(ctx, true, Request{Role: "implementation"})
			if err != nil {
				t.Fatal(err)
			}
			var write func(context.Context, json.RawMessage) (any, error)
			for _, tool := range tools {
				if tool.Name == "write_file" {
					write = tool.Execute
				}
			}
			if write == nil {
				t.Fatal("missing ordinary writer")
			}
			raw, _ := json.Marshal(value.Map{"path": ordinaryPath, "content": "foreign\n", "expected_sha256": ordinaryExpected})
			blocked, stop := context.WithTimeout(ctx, 200*time.Millisecond)
			_, err = write(blocked, raw)
			stop()
			if !errors.Is(err, context.DeadlineExceeded) {
				close(resume)
				t.Fatal("cooperating ordinary writer escaped physical parent lock", kind, err)
			}
			close(resume)
			select {
			case got := <-done:
				if got.err != nil || !got.out.Complete {
					t.Fatal(got.out, got.err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if _, err = write(ctx, raw); err == nil {
				t.Fatal("stale ordinary comparison overwrote accepted effect")
			}
			rows, err := f.store.SourceEdits("")
			if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
				t.Fatal(rows, err)
			}
			destination := effect.Path
			data, err := os.ReadFile(filepath.Join(root, destination))
			want := "after\n"
			if effect.Kind == "rename" {
				want = "before\n"
			}
			if err != nil || string(data) != want || f.calls != 1 {
				t.Fatal("accepted effect overwritten/replayed", string(data), err, f.calls)
			}
		})
	}
}
