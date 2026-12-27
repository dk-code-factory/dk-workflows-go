package integrations

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const DocumentationProvider = "documentation"

type documentationRegistration struct {
	Repository      string `json:"repository"`
	Product         string `json:"product"`
	Version         string `json:"version"`
	VersionHeader   string `json:"version_header,omitempty"`
	PrincipalHeader string `json:"principal_header,omitempty"`
}

var documentationVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
var documentationHeader = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
var documentationPrincipal = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@/-]{0,127}$`)

func documentationDrift(req config.IntegrationRequirement) error {
	return accessError(req, Drifted, "documentation version, content or source identity changed; refresh the affected task")
}

func (b Broker) readDocumentation(ctx context.Context, req config.IntegrationRequirement, role string) (result, error) {
	c, read, err := b.registry(req, role)
	if err != nil {
		return result{}, err
	}
	registered := c.Documentation
	if registered == nil || c.UserEnv != "" || c.Server != "" || c.Plugin != "" || read.Tool != "" || len(read.Arguments) != 0 {
		return result{}, accessError(req, Unavailable, "invalid documentation-only source registration")
	}
	subject, err := tasks.RepositoryIdentity(b.Repository)
	if err != nil || registered.Repository != subject["repository"] {
		return result{}, accessError(req, Denied, "documentation registration belongs to another repository")
	}
	_, repoScope, _ := strings.Cut(registered.Repository, "/")
	pr := ""
	if !strings.EqualFold(req.Scope, repoScope) {
		repo, number, exact := strings.Cut(req.Scope, "#")
		pr = "https://" + registered.Repository + "/pull/" + number
		selected, err := tasks.Identity(registered.Repository, b.PR)
		if !exact || !strings.EqualFold(repo, repoScope) || err != nil || selected["pr"] != pr {
			return result{}, accessError(req, Denied, "documentation registration is outside the selected repository or PR scope")
		}
	}
	endpoint, err := documentationEndpoint(c.URL)
	if err != nil || !exactDocumentationVersion(registered.Version) || !documentationVersion.MatchString(registered.Product) {
		return result{}, accessError(req, Unavailable, "the private registry must pin a valid document URL, product and version")
	}
	basis := "exact HTTPS URL with version path segment"
	if registered.VersionHeader == "" {
		if !slices.Contains(strings.Split(endpoint.Path, "/"), registered.Version) {
			return result{}, accessError(req, Unavailable, "documentation requires an exact version path segment or a version header")
		}
	} else {
		if !documentationHeader.MatchString(registered.VersionHeader) {
			return result{}, accessError(req, Unavailable, "invalid documentation version header registration")
		}
		basis = "publisher response header " + http.CanonicalHeaderKey(registered.VersionHeader)
	}
	token := ""
	if c.TokenEnv != "" {
		if !credentialName.MatchString(c.TokenEnv) || !documentationHeader.MatchString(registered.PrincipalHeader) {
			return result{}, accessError(req, Unavailable, "authenticated documentation requires a credential reference and principal header")
		}
		token = b.env(c.TokenEnv)
		if token == "" {
			return result{}, accessError(req, Denied, "configured documentation credentials are unavailable")
		}
	} else if registered.PrincipalHeader != "" {
		return result{}, accessError(req, Unavailable, "a documentation principal header requires an authenticated registration")
	}
	headers := http.Header{
		"Accept":          {"text/plain, text/markdown, text/html, application/json"},
		"Accept-Encoding": {"identity"},
		"Cache-Control":   {"no-cache"},
	}
	body, received, err := b.exchangeLimited(ctx, req, http.MethodGet, endpoint.String(), token, "", headers, nil, 0, decisions.DocumentationMaxBytes)
	if err != nil {
		return result{}, err
	}
	media, parameters, err := mime.ParseMediaType(received.Get("Content-Type"))
	charset := parameters["charset"]
	encodings := received.Values("Content-Encoding")
	if err != nil || len(received.Values("Content-Type")) != 1 || len(received.Values("Content-Range")) > 0 ||
		len(encodings) > 1 || len(encodings) == 1 && !strings.EqualFold(encodings[0], "identity") ||
		strings.TrimSpace(string(body)) == "" || charset != "" && !strings.EqualFold(charset, "utf-8") {
		return result{}, accessError(req, Unavailable, "documentation response lacks complete UTF-8 source content")
	}
	switch media {
	case "text/plain", "text/markdown", "text/html", "application/json":
	default:
		return result{}, accessError(req, Unavailable, "documentation does not have a supported text media type")
	}
	principal := "public"
	if token != "" {
		principals := received.Values(registered.PrincipalHeader)
		if len(principals) != 1 || !documentationPrincipal.MatchString(principals[0]) || principals[0] == token || strings.Contains(string(body), token) {
			return result{}, accessError(req, Unavailable, "documentation access principal could not be verified")
		}
		principal = principals[0]
	}
	if registered.VersionHeader != "" {
		versions := received.Values(registered.VersionHeader)
		if len(versions) != 1 || !documentationVersion.MatchString(versions[0]) {
			return result{}, accessError(req, Unavailable, "publisher did not establish an unambiguous documentation version")
		}
		if versions[0] != registered.Version {
			return result{}, documentationDrift(req)
		}
	}
	identity := value.Map{"registration": registered, "requirement": req, "url": endpoint.String(), "principal": principal, "pr": pr}
	ref := decisions.DocumentationReference{
		DocumentationKnowledge: decisions.DocumentationKnowledge{URL: endpoint.String(), Version: registered.Version, ContentDigest: value.Hash(body)},
		Product:                registered.Product, VersionBasis: basis, Source: value.MustDigest(identity), Repository: registered.Repository, PR: pr,
	}
	return result{identity: identity, source: value.Map{"content_digest": ref.ContentDigest},
		document: decisions.DocumentationCapture{Reference: ref, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: string(body)}}, nil
}

func exactDocumentationVersion(version string) bool {
	switch strings.ToLower(version) {
	case "latest", "current", "stable", "next", "main", "master", "head":
		return false
	}
	return documentationVersion.MatchString(version)
}

func documentationEndpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" ||
		u.Fragment != "" || u.RawPath != "" || strings.ContainsAny(raw, "%#\\") ||
		u.Path == "" || len(raw) > 1024 || path.Clean(u.Path) != u.Path || strings.ToLower(u.Host) != u.Host || u.String() != raw {
		return nil, errors.New("documentation URL must be an exact canonical HTTPS endpoint")
	}
	return u, nil
}
