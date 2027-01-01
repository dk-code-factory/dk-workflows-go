package releases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (c Controller) tag(ctx context.Context, name string) (value.Map, error) {
	ref, err := c.get(ctx, "git/ref/tags/"+name)
	object := value.Obj(ref["object"])
	id := value.String(object["sha"])
	if err != nil || ref["ref"] != "refs/tags/"+name || object["type"] != "tag" || !sha.MatchString(id) {
		return nil, errors.Join(err, errors.New("annotated release tag missing"))
	}
	tag, err := c.get(ctx, "git/tags/"+id)
	target := value.Obj(tag["object"])
	if err != nil || tag["sha"] != id || tag["tag"] != name || value.Obj(tag["verification"])["verified"] != true || target["type"] != "commit" || !sha.MatchString(value.String(target["sha"])) {
		return nil, errors.Join(err, errors.New("signed tag verification failed"))
	}
	return value.Map{"tag": id, "commit": target["sha"]}, nil
}

func (c Controller) published(ctx context.Context, v, source string) (value.Map, error) {
	name := v
	lang := c.language()
	if lang == "java" || lang == "csharp" {
		name = v[1:]
	}
	tag, err := c.tag(ctx, name)
	if err != nil {
		return nil, err
	}
	tags := value.Map{name: tag}
	if lang == "golang" {
		for _, module := range []string{"shared/", "sdkv1/", "sdkv2/"} {
			m, e := c.tag(ctx, module+name)
			if e != nil || m["commit"] != tag["commit"] {
				return nil, errors.Join(e, errors.New("module release revisions differ"))
			}
			tags[module+name] = m
		}
	}
	target := value.String(tag["commit"])
	if lang == "cpp" || lang == "csharp" {
		// These publish a signed sibling of the landed version commit.
		landed, e := c.get(ctx, "git/commits/"+source)
		if e != nil {
			return nil, e
		}
		signed, e := c.get(ctx, "git/commits/"+target)
		parents := value.List(landed["parents"])
		other := value.List(signed["parents"])
		tree := value.String(value.Obj(landed["tree"])["sha"])
		if e != nil || landed["sha"] != source || signed["sha"] != target || !sha.MatchString(tree) || value.Obj(signed["tree"])["sha"] != tree || len(parents) < 1 || len(other) != 1 || !sha.MatchString(value.String(value.Obj(parents[0])["sha"])) || value.Obj(other[0])["sha"] != value.Obj(parents[0])["sha"] {
			return nil, errors.Join(e, errors.New("signed release differs from merged source"))
		}
	} else if source != target {
		comparison, e := c.get(ctx, "compare/"+source+"..."+target)
		if e != nil || comparison["status"] != "ahead" || value.Obj(comparison["merge_base_commit"])["sha"] != source {
			return nil, errors.Join(e, errors.New("release is not based on dispatched source"))
		}
	}
	release, err := c.get(ctx, "releases/tags/"+name)
	if err != nil || release["tag_name"] != name || value.Int(release["id"]) <= 0 || release["draft"] != false || release["prerelease"] != false || !value.Text(release["published_at"]) || lang == "cpp" && release["immutable"] != true {
		return nil, errors.Join(err, errors.New("published stable release missing"))
	}
	assets := value.Map{}
	for _, raw := range value.List(release["assets"]) {
		a := value.Obj(raw)
		key := value.String(a["name"])
		if key == "" || assets[key] != nil || a["state"] != "uploaded" || value.Int(a["size"]) < 1 || !artifactDigest.MatchString(value.String(a["digest"])) {
			return nil, errors.New("release asset metadata incomplete")
		}
		assets[key] = a["digest"]
	}
	return value.Map{"tags": tags, "release": release["id"], "assets": assets}, nil
}

func (c Controller) verify(ctx context.Context, r Request) (value.Map, error) {
	return c.verifyWith(ctx, r, registryRead)
}
func (c Controller) verifyWith(ctx context.Context, r Request, read reader) (value.Map, error) {
	if version(r.Version) < 0 {
		return nil, errors.New("exact release version required")
	}
	lang := c.language()
	_, pr := pullAdapters[lang]
	if _, ok := adapters[lang]; !ok && !pr {
		return nil, errors.New("unknown release adapter")
	}
	observe := c.status
	if pr {
		observe = c.pullStatus
	}
	current, err := observe(ctx, r)
	if err != nil {
		return nil, err
	}
	phase := value.Obj(current["publish"])
	source := value.String(value.Obj(phase["receipt"])["head"])
	if pr {
		source = value.String(value.Obj(current["merge"])["commit"])
	}
	if current["recover"] != nil {
		phase = value.Obj(current["recover"])
	}
	id := value.Int(value.Obj(phase["receipt"])["run"])
	attempt := value.Int(phase["attempt"])
	if !sha.MatchString(source) || phase["state"] != "completed" || phase["conclusion"] != "success" || attempt <= 0 || id <= 0 {
		return nil, errors.New("successful publication run required, preserve partial state")
	}
	result, err := c.published(ctx, r.Version, source)
	if err != nil {
		return nil, err
	}
	result["repository"], result["version"], result["source"], result["run"], result["attempt"] = r.Repository, r.Version, source, id, attempt
	if lang != "cpp" {
		packages, e := registry(ctx, read, lang, r.Version)
		if e != nil {
			return nil, e
		}
		if lang == "java" {
			name := "load-balancing-" + strings.TrimPrefix(r.Version, "v") + ".jar"
			for _, raw := range packages {
				if value.Obj(result["assets"])[name] != "sha256:"+value.String(value.Obj(raw)["sha256"]) {
					return nil, errors.New("Maven and release assets disagree")
				}
			}
		}
		result["packages"] = packages
	}
	fresh, err := observe(ctx, r)
	if err != nil || !value.Equal(current, fresh) {
		return nil, errors.Join(err, errors.New("publication changed during registry verification"))
	}
	for name, want := range value.Obj(result["tags"]) {
		got, e := c.tag(ctx, name)
		if e != nil || !value.Equal(want, got) {
			return nil, errors.Join(e, errors.New("release tag moved"))
		}
	}
	file := filepath.Join(c.Journal.Root, value.MustDigest(r.Repository), fmt.Sprintf("verified-%s.receipt", r.Version))
	unlock, err := storage.Lock(ctx, file+".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	previous, err := storage.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		err = storage.Write(file, result)
	} else if err == nil && !value.Equal(previous, result) {
		return nil, errors.New("publication differs from original verification receipt")
	}
	if err != nil {
		return nil, err
	}
	return value.Map{"verified": true, "evidence": result, "receipt": file}, nil
}
