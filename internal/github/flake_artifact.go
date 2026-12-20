package github

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// FlakeArtifact returns the artifact archive only when GitHub ties it to the
// exact selected run and commit and confirms the downloaded content digest.
// Its caller must bind name and contents to a particular attempt and job.
func FlakeArtifact(ctx context.Context, api API, repository string, job FlakeJob, name string) (*zip.Reader, string, error) {
	invalid := errors.New("exact CI named-test artifact unavailable, invalid, or ambiguous")
	endpoint := fmt.Sprintf("repos/%s/actions/runs/%d/artifacts?name=%s&per_page=10", repository, job.Run, url.QueryEscape(name))
	raw, err := api.Call(ctx, "GET", endpoint, nil)
	items := value.List(value.Obj(raw)["artifacts"])
	if err != nil || len(items) != 1 || !value.Equal(value.Obj(raw)["total_count"], 1) {
		return nil, "", errors.Join(err, invalid)
	}
	a := value.Obj(items[0])
	run := value.Obj(a["workflow_run"])
	id, length := value.Int(a["id"]), value.Int(a["size_in_bytes"])
	resource, ok := api.(CIResourceAPI)
	if !ok || id <= 0 || length <= 0 || length > maxFlakeLogArchive || a["expired"] != false ||
		a["name"] != name || run["head_sha"] != job.Head || !value.Equal(run["id"], job.Run) {
		return nil, "", invalid
	}
	data, truncated, err := resource.CIResource(ctx, fmt.Sprintf("repos/%s/actions/artifacts/%d/zip", repository, id), maxFlakeLogArchive)
	digest := value.Hash(data)
	if err != nil || truncated || len(data) != length || a["digest"] != "sha256:"+digest {
		return nil, "", errors.Join(err, invalid)
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, "", invalid
	}
	return archive, digest, nil
}
