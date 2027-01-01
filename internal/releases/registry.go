package releases

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Registry requests never inherit GitHub credentials. Only fixed package
// coordinates and validated numeric versions may influence request URLs.
func registryRead(ctx context.Context, url string, limit int64) ([]byte, error) {
	client := http.Client{Timeout: 20 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) == 1 && via[0].URL.Host == "proxy.golang.org" && req.URL.Host == "storage.googleapis.com" && req.URL.Scheme == "https" && req.URL.User == nil {
			return nil
		}
		return errors.New("unexpected registry redirect")
	}}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "dk-workflows-go release verification (github.com/dk-code-factory/dk-workflows-go)")
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("registry request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("registry reported status %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > limit {
		return nil, errors.New("invalid registry response size")
	}
	return raw, nil
}

type reader func(context.Context, string, int64) ([]byte, error)

func registry(ctx context.Context, read reader, lang, v string) (value.Map, error) {
	if version(v) < 0 {
		return nil, errors.New("stable version required")
	}
	bare := v[1:]
	result := value.Map{}
	metadata := func(url string) (value.Map, error) {
		raw, err := read(ctx, url, 4<<20)
		if err != nil {
			return nil, err
		}
		data, err := value.Decode(raw)
		if err != nil || value.Obj(data) == nil {
			return nil, errors.New("invalid registry metadata")
		}
		return value.Obj(data), nil
	}
	download := func(url, magic, want string) error {
		raw, err := read(ctx, url, 64<<20)
		if err != nil {
			return err
		}
		if len(raw) <= len(magic) || string(raw[:len(magic)]) != magic {
			return errors.New("registry package format mismatch")
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(raw))
		if want != "" {
			sum := sha512.Sum512(raw)
			if want != "sha512-"+base64.StdEncoding.EncodeToString(sum[:]) && want != digest {
				return errors.New("package checksum differs from registry metadata")
			}
		}
		result[url] = value.Map{"sha256": digest, "bytes": len(raw)}
		return nil
	}
	const zip = "PK\x03\x04"
	const gzip = "\x1f\x8b"
	var err error
	switch lang {
	case "golang":
		for _, module := range []string{"shared", "sdkv1", "sdkv2"} {
			root := "https://proxy.golang.org/github.com/scylladb/alternator-client-golang/" + module + "/@v/" + v
			info, e := metadata(root + ".info")
			if e != nil || info["Version"] != v {
				return nil, errors.Join(e, errors.New("module version not available"))
			}
			if e = download(root+".zip", zip, ""); e != nil {
				return nil, e
			}
		}
	case "java":
		err = download("https://repo.maven.apache.org/maven2/com/scylladb/alternator/load-balancing/"+bare+"/load-balancing-"+bare+".jar", zip, "")
	case "csharp":
		err = download("https://api.nuget.org/v3-flatcontainer/scylladb.alternator/"+bare+"/scylladb.alternator."+bare+".nupkg", zip, "")
	case "javascript":
		m, e := metadata("https://registry.npmjs.org/@scylladb%2falternator-client/" + bare)
		dist := value.Obj(m["dist"])
		url := "https://registry.npmjs.org/@scylladb/alternator-client/-/alternator-client-" + bare + ".tgz"
		if e != nil || m["name"] != "@scylladb/alternator-client" || m["version"] != bare || dist["tarball"] != url || !strings.HasPrefix(value.String(dist["integrity"]), "sha512-") {
			return nil, errors.Join(e, errors.New("npm identity mismatch"))
		}
		err = download(url, gzip, value.String(dist["integrity"]))
	case "rust":
		m, e := metadata("https://crates.io/api/v1/crates/alternator-client/" + bare)
		item := value.Obj(m["version"])
		if e != nil || item["crate"] != "alternator-client" || item["num"] != bare || item["yanked"] != false || !validChecksum(item["checksum"]) {
			return nil, errors.Join(e, errors.New("crate identity mismatch"))
		}
		err = download("https://static.crates.io/crates/alternator-client/alternator-client-"+bare+".crate", gzip, value.String(item["checksum"]))
	case "python":
		m, e := metadata("https://pypi.org/pypi/alternator-client/" + bare + "/json")
		info := value.Obj(m["info"])
		if e != nil || info["name"] != "alternator-client" || info["version"] != bare {
			return nil, errors.Join(e, errors.New("PyPI identity mismatch"))
		}
		kinds := map[string]bool{}
		rows := value.List(m["urls"])
		if len(rows) > 12 {
			return nil, errors.New("unexpected PyPI file count")
		}
		for _, raw := range rows {
			item := value.Obj(raw)
			url := value.String(item["url"])
			name := value.String(item["filename"])
			kind := value.String(item["packagetype"])
			sum := value.Obj(item["digests"])["sha256"]
			magic := map[string]string{"bdist_wheel": zip, "sdist": gzip}[kind]
			if magic == "" || item["yanked"] != false || !validChecksum(sum) || !strings.HasPrefix(url, "https://files.pythonhosted.org/packages/") || !strings.HasSuffix(url, "/"+name) || strings.ContainsAny(url, "?#") || name != "alternator_client-"+bare+map[string]string{"bdist_wheel": "-py3-none-any.whl", "sdist": ".tar.gz"}[kind] {
				return nil, errors.New("invalid Python distribution")
			}
			if e = download(url, magic, value.String(sum)); e != nil {
				return nil, e
			}
			kinds[kind] = true
		}
		if len(kinds) != 2 || len(result) != len(rows) {
			return nil, errors.New("incomplete Python release")
		}
	default:
		return nil, errors.New("no package registry for adapter")
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}
func validChecksum(v any) bool {
	b, e := hex.DecodeString(value.String(v))
	return e == nil && len(b) == sha256.Size
}
