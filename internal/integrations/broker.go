// Package integrations reads explicitly configured external sources for Go-owned tasks.
package integrations

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const SourcePageBytes = 8 << 10
const maxResponse = 256 << 10

type Status string

const (
	Available   Status = "available"
	Missing     Status = "missing"
	Denied      Status = "permission-denied"
	Unavailable Status = "temporarily-unavailable"
	// Drifted means a successful current read confirmed different evidence.
	Drifted Status = "needs-refresh"
)

type AccessError struct {
	Status      Status
	Requirement config.IntegrationRequirement
	message     string
}

func (e *AccessError) Error() string {
	r := e.Requirement
	return fmt.Sprintf("%s integration %s:%s %s (%s): %s", e.Status, r.Provider, r.Connection, r.Operation, r.Scope, e.message)
}

type Broker struct {
	GitHub               github.API
	Repository, Checkout string
	PR                   string
	Locations            storage.Locations
	// Client and Lookup are dependency injection for offline fixtures. The
	// production client has no redirect or automatic retries.
	Client *http.Client
	Lookup func(string) string
}

type Observation struct {
	Requirement        config.IntegrationRequirement    `json:"requirement"`
	Identity           string                           `json:"identity"`
	Revision           string                           `json:"revision"`
	Documentation      decisions.DocumentationReference `json:"documentation,omitzero"`
	DocumentationProof string                           `json:"documentation_proof,omitempty"`
}

type result struct {
	identity value.Map
	source   value.Map
	preview  value.Map
	document decisions.DocumentationCapture
}

type connection struct {
	Provider      string                     `json:"provider"`
	URL           string                     `json:"url"`
	TokenEnv      string                     `json:"token_env"`
	UserEnv       string                     `json:"user_env,omitempty"`
	Server        string                     `json:"server,omitempty"`
	Plugin        string                     `json:"plugin,omitempty"`
	Reads         []reader                   `json:"reads,omitempty"`
	Reviews       []reviewRegistration       `json:"reviews,omitempty"`
	Documentation *documentationRegistration `json:"documentation,omitempty"`
}

type reader struct {
	Operation string    `json:"operation"`
	Scope     string    `json:"scope"`
	Roles     []string  `json:"roles"`
	Tool      string    `json:"tool,omitempty"`
	Arguments value.Map `json:"arguments,omitempty"`
}

var credentialName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)
var remoteTool = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,96}$`)
var externalPlugin = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}:[A-Za-z0-9_.-]{1,64}$`)

func accessError(r config.IntegrationRequirement, status Status, message string) error {
	return &AccessError{Status: status, Requirement: r, message: message}
}

func (b Broker) env(key string) string {
	if b.Lookup != nil {
		return b.Lookup(key)
	}
	return os.Getenv(key)
}

func (b Broker) registeredConnection(req config.IntegrationRequirement) (connection, error) {
	var record struct {
		Version     int                   `json:"version"`
		Connections map[string]connection `json:"connections"`
	}
	path := b.env("DK_WORKFLOWS_INTEGRATIONS_FILE")
	if path == "" {
		return connection{}, accessError(req, Missing, "no integration registry configured")
	}
	if !filepath.IsAbs(path) || b.Checkout == "" || storage.Outside(path, b.Checkout) != nil {
		return connection{}, accessError(req, Denied, "registry must be an absolute private file outside the checkout")
	}
	raw, mode, err := storage.ReadRegular(path, 64<<10)
	if errors.Is(err, os.ErrNotExist) {
		return connection{}, accessError(req, Missing, "configured integration registry is absent")
	}
	if err != nil || mode.Perm()&0077 != 0 || decodeObject(raw, &record) != nil || record.Version != 1 {
		return connection{}, accessError(req, Unavailable, "private integration registry is invalid or unreadable")
	}
	c, exists := record.Connections[req.Connection]
	if !exists {
		return connection{}, accessError(req, Missing, "named connection is absent")
	}
	if req.Provider != c.Provider {
		return connection{}, accessError(req, Denied, "connection provider does not match")
	}
	return c, nil
}

func (b Broker) registry(req config.IntegrationRequirement, role string) (connection, reader, error) {
	c, err := b.registeredConnection(req)
	if err != nil {
		return connection{}, reader{}, err
	}
	var allowed *reader
	for i := range c.Reads {
		read := &c.Reads[i]
		if read.Operation == req.Operation && read.Scope == req.Scope {
			if allowed != nil {
				return connection{}, reader{}, accessError(req, Unavailable, "connection has duplicate read registrations")
			}
			allowed = read
		}
	}
	if allowed == nil || !slices.Contains(allowed.Roles, role) {
		return connection{}, reader{}, accessError(req, Denied, "read operation and scope are not allowed for the task role")
	}
	return c, *allowed, nil
}

func decodeObject(raw []byte, target any) error {
	if !utf8.Valid(raw) {
		return errors.New("invalid UTF-8 in integration response")
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	d.UseNumber()
	if err := d.Decode(target); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("expected one JSON document")
	}
	return nil
}

func (b Broker) Observe(ctx context.Context, requirement config.IntegrationRequirement, role string) (Observation, error) {
	if requirement.Operation == ReviewOperation {
		review, err := b.reviewCapability(ctx, requirement, role)
		return review.observation, err
	}
	result, err := b.read(ctx, requirement, role)
	if err != nil {
		return Observation{}, err
	}
	if requirement.Provider == DocumentationProvider {
		store, err := decisions.New(b.Locations, b.Repository, b.Checkout)
		if err != nil {
			return Observation{}, accessError(requirement, Unavailable, "private documentation proof storage is unavailable")
		}
		if err := store.RetainDocumentation(ctx, result.document); err != nil {
			return Observation{}, accessError(requirement, Unavailable, "private documentation proof could not be retained or verified")
		}
	}
	return observed(requirement, result), nil
}

// ReadCurrent returns source data only while the task's original scoped proof
// still matches. The worker cannot change the target, request or credentials.
func (b Broker) ReadCurrent(ctx context.Context, proof Observation, role string) (value.Map, error) {
	if proof.Requirement.Provider == DocumentationProvider {
		return b.ReadDocumentation(ctx, proof, role, 0)
	}
	if proof.Requirement.Operation == ReviewOperation {
		_, err := b.currentReview(ctx, proof, role)
		return nil, err
	}
	result, err := b.read(ctx, proof.Requirement, role)
	if err != nil {
		return nil, err
	}
	if observed(proof.Requirement, result) != proof {
		return nil, accessError(proof.Requirement, Drifted, "source or access identity changed; refresh the affected task")
	}
	return result.preview, nil
}

func (b Broker) ReadDocumentation(ctx context.Context, proof Observation, role string, offset int) (value.Map, error) {
	if proof.Requirement.Provider != DocumentationProvider {
		return nil, errors.New("documentation tool requires its original document observation")
	}
	result, err := b.read(ctx, proof.Requirement, role)
	if err != nil {
		return nil, err
	}
	if observed(proof.Requirement, result) != proof {
		return nil, documentationDrift(proof.Requirement)
	}
	return result.document.CurrentPage(offset)
}

func observed(r config.IntegrationRequirement, result result) Observation {
	proof := Observation{Requirement: r, Identity: value.MustDigest(result.identity), Revision: value.MustDigest(result.source)}
	if r.Provider == DocumentationProvider {
		proof.Documentation = result.document.Reference
		proof.DocumentationProof = result.document.Reference.ID()
	}
	return proof
}

func (b Broker) read(ctx context.Context, req config.IntegrationRequirement, role string) (result, error) {
	if err := req.Validate(); err != nil {
		return result{}, err
	}
	if err := config.ValidateRole(role); err != nil {
		return result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var data result
	var err error
	if req.Provider == DocumentationProvider {
		return b.readDocumentation(ctx, req, role)
	}
	if req.Provider == "github" {
		data, err = b.readGitHub(ctx, req, role)
	} else {
		c, read, configErr := b.registry(req, role)
		if configErr != nil {
			return result{}, configErr
		}
		endpoint, token, connectErr := b.endpoint(req, c)
		if connectErr != nil {
			return result{}, connectErr
		}
		if req.Provider == "jira" {
			data, err = b.readJira(ctx, req, c, endpoint, token)
		} else {
			data, err = b.readMCP(ctx, req, c, read, endpoint, token)
		}
	}
	if err != nil {
		return result{}, err
	}
	// Bind the observation to the provider's original bounded source,
	// including any tail omitted only to fit the encoded tool page.
	data.preview = maps.Clone(data.source)
	if !fitSourcePage(data.preview) {
		return result{}, accessError(req, Unavailable, "source exceeds the bounded read size")
	}
	return data, nil
}

func (b Broker) endpoint(r config.IntegrationRequirement, c connection) (*url.URL, string, error) {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		!credentialName.MatchString(c.TokenEnv) || c.UserEnv != "" && !credentialName.MatchString(c.UserEnv) {
		return nil, "", accessError(r, Unavailable, "invalid trusted endpoint or credential reference")
	}
	token := b.env(c.TokenEnv)
	if token == "" {
		return nil, "", accessError(r, Denied, "configured credentials are unavailable")
	}
	return u, token, nil
}

func (b Broker) exchange(ctx context.Context, r config.IntegrationRequirement, method, endpoint, token, user string, headers http.Header, body io.Reader, rpcID int) ([]byte, http.Header, error) {
	return b.exchangeLimited(ctx, r, method, endpoint, token, user, headers, body, rpcID, maxResponse)
}

func (b Broker) exchangeLimited(ctx context.Context, r config.IntegrationRequirement, method, endpoint, token, user string, headers http.Header, body io.Reader, rpcID int, limit int) ([]byte, http.Header, error) {
	client := http.Client{}
	if b.Client != nil {
		client = *b.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, nil, accessError(r, Unavailable, "cannot construct the registered request")
	}
	request.Header = headers.Clone()
	if user != "" {
		request.SetBasicAuth(user, token)
	} else if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, accessError(r, Unavailable, "transport unavailable")
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == 401 || response.StatusCode == 403 && response.Header.Get("Retry-After") == "":
		return nil, nil, accessError(r, Denied, "native service denied access")
	case response.StatusCode < 200 || response.StatusCode >= 300 || r.Provider == DocumentationProvider && response.StatusCode != http.StatusOK:
		return nil, nil, accessError(r, Unavailable, "native service did not establish access")
	}
	var bodyBytes []byte
	kind, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if rpcID > 0 && kind == "text/event-stream" {
		bodyBytes, err = readMCPEvent(response.Body, rpcID)
	} else {
		bodyBytes, err = io.ReadAll(io.LimitReader(response.Body, int64(limit)+1))
	}
	if err != nil || len(bodyBytes) > limit || !utf8.Valid(bodyBytes) {
		return nil, nil, accessError(r, Unavailable, "native response is unavailable or oversized")
	}
	return bodyBytes, response.Header, nil
}

// A Streamable HTTP server can leave its SSE connection open after the
// response. Stop as soon as its matching event arrives; bound all prior events.
func readMCPEvent(body io.Reader, id int) ([]byte, error) {
	stream := bufio.NewScanner(io.LimitReader(body, maxResponse+1))
	stream.Buffer(make([]byte, 4096), maxResponse)
	var event bytes.Buffer
	for stream.Scan() {
		line := stream.Bytes()
		event.Write(line)
		event.WriteByte('\n')
		if len(line) == 0 {
			if mcpResponse(event.Bytes(), "text/event-stream", id) != nil {
				return event.Bytes(), nil
			}
			event.Reset()
		}
	}
	if err := stream.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("MCP response event did not arrive")
}

// Keep identity and revision metadata intact. JSON escaping can expand a
// provider's bounded text beyond the tool page, so shorten only its preview.
func fitSourcePage(source value.Map) bool {
	fits := func() bool {
		b, err := json.Marshal(source)
		return err == nil && len(b) <= SourcePageBytes
	}
	if fits() {
		return true
	}
	for _, key := range []string{"body", "description", "text"} {
		text, ok := source[key].(string)
		if !ok {
			continue
		}
		source["truncated"] = true
		low, high := 0, len(text)
		for low < high {
			mid := (low + high + 1) / 2
			source[key], _ = sourceText(text, mid)
			if fits() {
				low = mid
			} else {
				high = mid - 1
			}
		}
		source[key], _ = sourceText(text, low)
		return source[key] != "" && fits()
	}
	return false
}

func sourceText(s any, limit int) (string, bool) {
	text := value.String(s)
	if len(text) <= limit {
		return text, false
	}
	for !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit], true
}
