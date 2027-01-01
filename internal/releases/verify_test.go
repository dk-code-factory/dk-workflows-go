package releases

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const testZip = "PK\x03\x04archive"
const testGzip = "\x1f\x8bpackage"

func packageReader(ctx context.Context, path string, limit int64) ([]byte, error) {
	switch {
	case strings.HasSuffix(path, ".info"):
		return []byte(`{"Version":"v1.0.1"}`), nil
	case strings.HasSuffix(path, ".zip"), strings.HasSuffix(path, ".jar"), strings.HasSuffix(path, ".nupkg"), strings.HasSuffix(path, ".whl"):
		return []byte(testZip), nil
	case strings.HasSuffix(path, ".crate"), strings.HasSuffix(path, ".tgz"), strings.HasSuffix(path, ".tar.gz"):
		return []byte(testGzip), nil
	case path == "https://registry.npmjs.org/@scylladb%2falternator-client/1.0.1":
		sum := sha512.Sum512([]byte(testGzip))
		return []byte(fmt.Sprintf(`{"name":"@scylladb/alternator-client","version":"1.0.1","dist":{"tarball":"https://registry.npmjs.org/@scylladb/alternator-client/-/alternator-client-1.0.1.tgz","integrity":"sha512-%s"}}`, base64.StdEncoding.EncodeToString(sum[:]))), nil
	case path == "https://crates.io/api/v1/crates/alternator-client/1.0.1":
		return []byte(fmt.Sprintf(`{"version":{"crate":"alternator-client","num":"1.0.1","yanked":false,"checksum":"%x"}}`, sha256.Sum256([]byte(testGzip)))), nil
	case path == "https://pypi.org/pypi/alternator-client/1.0.1/json":
		return []byte(fmt.Sprintf(`{"info":{"name":"alternator-client","version":"1.0.1"},"urls":[{"filename":"alternator_client-1.0.1-py3-none-any.whl","packagetype":"bdist_wheel","yanked":false,"url":"https://files.pythonhosted.org/packages/a/alternator_client-1.0.1-py3-none-any.whl","digests":{"sha256":"%x"}},{"filename":"alternator_client-1.0.1.tar.gz","packagetype":"sdist","yanked":false,"url":"https://files.pythonhosted.org/packages/b/alternator_client-1.0.1.tar.gz","digests":{"sha256":"%x"}}]}`, sha256.Sum256([]byte(testZip)), sha256.Sum256([]byte(testGzip)))), nil
	}
	return nil, errors.New("unexpected registry path")
}

type verifyFixture struct {
	*fixture
	tags          map[string]string
	fail, invalid bool
}

func (f verifyFixture) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	route := strings.TrimPrefix(path, "repos/scylladb/alternator-client-"+f.language+"/")
	switch {
	case strings.HasPrefix(route, "git/ref/tags/"):
		ref := strings.TrimPrefix(route, "git/ref/")
		id := fmt.Sprintf("%040x", sha256.Sum256([]byte(ref)))[:40]
		f.tags[id] = strings.TrimPrefix(ref, "tags/")
		return value.Map{"ref": "refs/" + ref, "object": value.Map{"type": "tag", "sha": id}}, nil
	case strings.HasPrefix(route, "git/tags/"):
		id := strings.TrimPrefix(route, "git/tags/")
		return value.Map{"tag": f.tags[id], "sha": id, "verification": value.Map{"verified": !f.invalid}, "object": value.Map{"type": "commit", "sha": f.head}}, nil
	case strings.HasPrefix(route, "git/commits/"):
		return value.Map{"sha": f.head, "parents": []any{value.Map{"sha": strings.Repeat("f", 40)}}, "tree": value.Map{"sha": strings.Repeat("e", 40)}}, nil
	case strings.HasPrefix(route, "releases/tags/"):
		name := "v1.0.1"
		if f.language == "java" || f.language == "csharp" {
			name = name[1:]
		}
		if !strings.HasSuffix(route, "/"+name) {
			return nil, errors.New("incorrect tag")
		}
		assets := []any{}
		if f.language == "java" {
			assets = append(assets, value.Map{"name": "load-balancing-1.0.1.jar", "digest": fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(testZip))), "size": len(testZip), "state": "uploaded"})
		}
		return value.Map{"tag_name": name, "id": 8, "draft": false, "prerelease": false, "immutable": true, "published_at": "2026-01-01T00:00:00Z", "assets": assets}, nil
	case f.language == "java" && strings.HasPrefix(route, "tags?"):
		return []any{value.Map{"name": "1.0.0"}}, nil
	}
	raw, err := f.fixture.Call(ctx, method, path, body)
	if f.fail && route == "actions/runs/2" {
		value.Obj(raw)["conclusion"] = "failure"
	}
	return raw, err
}
func TestVerifyDispatch(t *testing.T) {
	t.Parallel()
	for lang := range adapters {
		c, api, r := setup(t, lang)
		f := &verifyFixture{fixture: api, tags: map[string]string{}}
		c.API = f
		ctx := c.Gate.Bind(t.Context())
		for _, phase := range []string{"preview", "publish"} {
			r.Action = "plan"
			m, err := c.Execute(ctx, r)
			if err != nil {
				t.Fatal(lang, err)
			}
			r.Version, r.Action, r.Approval = "v1.0.1", phase, value.String(m["preview_approval"])
			if phase == "publish" {
				r.Approval = value.String(m["publication_approval"])
			}
			if _, err = c.Execute(ctx, r); err != nil {
				t.Fatal(lang, err)
			}
		}
		r.Action = "verify"
		f.fail = true
		if _, err := c.verifyWith(ctx, r, packageReader); err == nil {
			t.Fatal("failed publication")
		}
		f.fail = false
		f.invalid = true
		if _, err := c.verifyWith(ctx, r, packageReader); err == nil {
			t.Fatal("invalid tag")
		}
		f.invalid = false
		m, err := c.verifyWith(ctx, r, packageReader)
		if err != nil || m["verified"] != true {
			t.Fatal(lang, m, err)
		}
		file := value.String(m["receipt"])
		original, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		changed := func(ctx context.Context, path string, n int64) ([]byte, error) {
			data, e := packageReader(ctx, path, n)
			if string(data) == testZip || string(data) == testGzip {
				data = append(data, 'X')
			}
			return data, e
		}
		if _, err = c.verifyWith(ctx, r, changed); err == nil {
			t.Fatal(lang, "changed publication")
		}
		fresh, err := os.ReadFile(file)
		if err != nil || string(fresh) != string(original) || f.sends != 2 {
			t.Fatal(lang, err)
		}
	}
}
func TestVerifyPullArtifacts(t *testing.T) {
	t.Parallel()
	for lang := range pullAdapters {
		c, api, _ := setup(t, lang)
		c.API = verifyFixture{fixture: api, tags: map[string]string{}}
		if _, err := c.published(t.Context(), "v1.0.1", api.head); err != nil {
			t.Fatal(lang, err)
		}
	}
	if _, err := registry(t.Context(), packageReader, "csharp", "v1.0.1"); err != nil {
		t.Fatal(err)
	}
}
