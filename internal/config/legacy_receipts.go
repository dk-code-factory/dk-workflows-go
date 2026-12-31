package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var policyNamespace = regexp.MustCompile("^[0-9a-f]{24}$")

// Upstream recorded a path for each readback. Match only its final namespace
// and filename against known stores. Never follow a path from private history.
func (h configurationHistory) receiptOwner(row, d value.Map, domain string, index int) (string, error) {
	progress := value.List(row["progress"])
	var path string
	if index >= 0 && index < len(progress) {
		path = value.String(value.Obj(value.Obj(progress[index])["receipt"])["path"])
	}
	dir, name := filepath.Base(filepath.Dir(path)), filepath.Base(path)
	valid := policyNamespace.MatchString(dir) && name == domain+".json"
	if domain == "completion" {
		valid = dir == "repositories" && strings.HasSuffix(name, ".txt") && policyNamespace.MatchString(strings.TrimSuffix(name, ".txt"))
	}
	if !valid || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("restore original readback receipt for %s/%s", row["id"], d["id"])
	}
	for _, owner := range domainOwners(domain, domainOwner(domain, h.repository, h.pr), h.upstream) {
		if owner == "" {
			continue
		}
		current, err := h.loader.domainPath(domain, owner)
		if err != nil {
			return "", err
		}
		if filepath.Base(filepath.Dir(current)) == dir && filepath.Base(current) == name {
			return sourceIdentity(owner), nil
		}
	}
	return "", nil
}
