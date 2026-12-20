package config

import (
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"sync"
	"unicode"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

const schemaBase = "https://raw.githubusercontent.com/dk-code-factory/dk-workflows/main/"

type schemaLoader struct{ fs fs.FS }

func (l schemaLoader) Load(url string) (any, error) {
	if !strings.HasPrefix(url, schemaBase) {
		return nil, fmt.Errorf("external schema loading is disabled")
	}
	b, e := fs.ReadFile(l.fs, "upstream/"+strings.TrimPrefix(url, schemaBase))
	if e != nil {
		return nil, e
	}
	v, err := value.Decode(b)
	if err == nil && (url == schemaBase+"codex/skills/dk-pr-fix/config.schema.json" || url == schemaBase+"codex/skills/dk-pr-review/config.schema.json") {
		permissions := value.Obj(value.Obj(value.Obj(v)["properties"])["permissions"])
		value.Obj(permissions["properties"])["dismiss_suggestions"] = value.Map{"type": "boolean", "default": false, "description": "Permit explicit automated finding dismissal through the authenticated GitHub web session."}
	}
	if err == nil && url == schemaBase+"schemas/invocation.schema.json" {
		// Go-only extension: keep the pinned upstream reference unchanged.
		settings := value.Obj(value.Obj(value.Obj(v)["$defs"])["settings"])
		value.Obj(settings["properties"])["integrations"] = IntegrationRequirementSchema()
		value.Obj(settings["properties"])["schedule"] = value.Map{
			"type": "string", "enum": []any{"each_cycle", "start", "end", "both"},
			"description": "Reviewer timing within one Go workflow run; omission means each_cycle.",
		}
		value.Obj(settings["properties"])["role"] = value.Map{
			"type": "string", "pattern": "^[a-z][a-z0-9-]*$",
			"not":         value.Map{"enum": []any{"worker", "agent", "default"}},
			"description": "Semantic responsibility of the assigned agent; required for custom tasks without a controller-assigned role.",
		}
	}
	if err == nil && url == schemaBase+"schemas/config.schema.json" {
		properties := value.Obj(value.Obj(v)["properties"])
		properties["validation"] = ValidationSchema()
		process := value.Obj(value.Obj(properties["processes"])["additionalProperties"])
		permissions := value.Obj(value.Obj(process["properties"])["permissions"])
		value.Obj(permissions["properties"])["dismiss_suggestions"] = value.Map{"type": "boolean"}
	}
	return v, err
}

type textPattern struct {
	pattern string
	reject  string
}

func (r textPattern) String() string { return r.pattern }
func (r textPattern) MatchString(s string) bool {
	nonspace := false
	for _, c := range s {
		if strings.ContainsRune(r.reject, c) {
			return false
		}
		if !unicode.IsSpace(c) {
			nonspace = true
		}
	}
	return nonspace
}
func compilePattern(s string) (jsonschema.Regexp, error) {
	switch s {
	case `^(?=[\s\S]*\S)(?![\s\S]*\u0000)[\s\S]*$`:
		return textPattern{s, "\x00"}, nil
	case `^(?=[\s\S]*\S)(?![\s\S]*[\r\n#\u0000])[\s\S]+$`:
		return textPattern{s, "\r\n#\x00"}, nil
	}
	s = strings.ReplaceAll(s, `(?![\s\S])`, "$")
	s = strings.ReplaceAll(s, `\u0000`, `\x{0000}`)
	return regexp.Compile(s)
}

var schemas sync.Map

const (
	schemaValidationCacheEntries = 256
	schemaValidationCacheKeySize = 16 << 10
)

type schemaValidationKey struct {
	path, canonical string
}

// Keep only successful predicates over immutable embedded schemas and exact
// canonical bytes. Entry and key-size limits bound retained payload to 4 MiB.
type schemaValidationCache struct {
	mu      sync.Mutex
	entries map[schemaValidationKey]struct{}
	order   [schemaValidationCacheEntries]schemaValidationKey
	oldest  int
}

func (c *schemaValidationCache) contains(key schemaValidationKey) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.entries[key]
	return ok
}

func (c *schemaValidationCache) remember(key schemaValidationKey) {
	if len(key.path) > schemaValidationCacheKeySize || len(key.canonical) > schemaValidationCacheKeySize-len(key.path) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; ok {
		return
	}
	if c.entries == nil {
		c.entries = make(map[schemaValidationKey]struct{}, schemaValidationCacheEntries)
	}
	// Own the path bytes rather than retain a caller's larger backing string.
	// canonical is already an owned conversion from Canonical's byte slice.
	key.path = strings.Clone(key.path)
	index := len(c.entries)
	if index == len(c.order) {
		index = c.oldest
		delete(c.entries, c.order[index])
		c.oldest = (c.oldest + 1) % len(c.order)
	}
	c.order[index] = key
	c.entries[key] = struct{}{}
}

var successfulSchemaValidations schemaValidationCache

func ValidateSchema(path string, v any) error {
	existing, ok := schemas.Load(path)
	if !ok {
		c := jsonschema.NewCompiler()
		c.UseLoader(schemaLoader{workflows.Assets})
		c.UseRegexpEngine(compilePattern)
		s, e := c.Compile(schemaBase + path)
		if e != nil {
			return e
		}
		existing, _ = schemas.LoadOrStore(path, s)
	}
	// Normalize typed slices and Go integers to the JSON value vocabulary.
	b, e := value.Canonical(v)
	if e != nil {
		return e
	}
	cacheable := len(path) <= schemaValidationCacheKeySize && len(b) <= schemaValidationCacheKeySize-len(path)
	var key schemaValidationKey
	if cacheable {
		key = schemaValidationKey{path: path, canonical: string(b)}
		if successfulSchemaValidations.contains(key) {
			return nil
		}
	}
	decoded, e := value.Decode(b)
	if e != nil {
		return e
	}
	if e = existing.(*jsonschema.Schema).Validate(decoded); e != nil {
		return fmt.Errorf("configuration fails %s: %w", path, e)
	}
	if cacheable {
		successfulSchemaValidations.remember(key)
	}
	return nil
}
